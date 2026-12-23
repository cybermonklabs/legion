//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

const (
	loadCompletionMsg    = "api: handoff completion answered"
	loadBehindMsg        = "intake: a durable consumer is behind its stream; every event it has not reached yet waits for it"
	loadListenerOldMsg   = "idle release: the Envoy listener's newest report is too old to release a pod on; a released pod would not be woken by a role or agent message"
	loadStageMsg         = "intake: fact stage timing"
	loadRefreshMsg       = "daemon: live records refresh timing (temporary)"
	loadTurnHolderMsg    = "intake: a fact held the fact turn (temporary)"
	loadRankReadMsg      = "delivery rank: a read (temporary)"
	loadConfirmFailedMsg = "apply the confirmation of a task"
	loadWaitsMsg         = "admission waits for what this issue waits on"
	loadRankFallbackMsg  = "delivery rank fallback: Dispatch serves no delivery-rank route"
	loadOpenedRunsMsg    = "opened the runs a start of an earlier release began"
	loadCutoverRepairMsg = "cutover merger repair: owed a start to "
	loadCutoverDuplicate = "; the repair ran at an earlier boot"
	loadNotStoredMsg     = intake.DispatchEventNotStoredLine
)

type loadLine struct {
	Time  time.Time
	Level string
	Msg   string
	attrs map[string]json.RawMessage
}

func readLoadLine(text []byte) (loadLine, error) {
	var attrs map[string]json.RawMessage
	if err := json.Unmarshal(text, &attrs); err != nil {
		return loadLine{}, fmt.Errorf("decode the log line: %w", err)
	}
	var line loadLine
	for _, field := range []struct {
		name string
		into any
	}{{"time", &line.Time}, {"level", &line.Level}, {"msg", &line.Msg}} {
		raw, ok := attrs[field.name]
		if !ok {
			return loadLine{}, fmt.Errorf("the log line has no %s: %s", field.name, text)
		}
		if err := json.Unmarshal(raw, field.into); err != nil {
			return loadLine{}, fmt.Errorf("decode the log line's %s: %w", field.name, err)
		}
	}
	line.attrs = attrs
	return line, nil
}

func (l loadLine) field(name string, into any) error {
	raw, ok := l.attrs[name]
	if !ok {
		return fmt.Errorf("the %q line of %s has no %s", l.Msg, l.Time.Format(time.RFC3339Nano), name)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("decode %s of the %q line of %s: %w", name, l.Msg, l.Time.Format(time.RFC3339Nano), err)
	}
	return nil
}

func (l loadLine) fields(named map[string]any) error {
	for name, into := range named {
		if err := l.field(name, into); err != nil {
			return err
		}
	}
	return nil
}

func (l loadLine) has(name string) bool {
	_, ok := l.attrs[name]
	return ok
}

type loadPass struct {
	At       time.Time
	Fact     string
	Owed     bool
	Began    time.Time
	Duration time.Duration
	Paid     uint64
	Reads    int
	Paused   bool
	Admitted int
	Released int
}

// Ended is when the pass committed: its beginning and its duration.
func (p loadPass) Ended() time.Time { return p.Began.Add(p.Duration) }

func (l loadLine) pass() (loadPass, error) {
	p := loadPass{At: l.Time}
	err := l.fields(map[string]any{"fact": &p.Fact, "owed": &p.Owed, "began": &p.Began, "duration": &p.Duration,
		"paid": &p.Paid, "reads": &p.Reads, "paused": &p.Paused, "admitted": &p.Admitted, "released": &p.Released})
	return p, err
}

type loadOwedFailure struct {
	At       time.Time
	Error    string
	Failures int
}

func (l loadLine) owedFailure() (loadOwedFailure, error) {
	f := loadOwedFailure{At: l.Time}
	err := l.fields(map[string]any{"error": &f.Error, "failures": &f.Failures})
	return f, err
}

type loadCompletion struct {
	At         time.Time
	Issue      string
	Role       string
	Claim      string
	HandoffID  string
	Status     int
	Code       string
	Took       time.Duration
	HasTook    bool
	Started    string
	HasStarted bool
}

func (l loadLine) completion() (loadCompletion, error) {
	c := loadCompletion{At: l.Time, HasTook: l.has("took"), HasStarted: l.has("started")}
	named := map[string]any{"issue": &c.Issue, "role": &c.Role, "claim": &c.Claim, "handoffId": &c.HandoffID,
		"status": &c.Status, "code": &c.Code}
	if c.HasTook {
		named["took"] = &c.Took
	}
	if c.HasStarted {
		named["started"] = &c.Started
	}
	err := l.fields(named)
	return c, err
}

type loadBehind struct {
	At            time.Time
	Consumer      string
	BehindSeconds int64
	Pending       uint64
	Delivered     int
	Subject       string
	StreamSeq     uint64
	PublishedAt   time.Time
}

func (l loadLine) behind() (loadBehind, error) {
	b := loadBehind{At: l.Time}
	err := l.fields(map[string]any{"consumer": &b.Consumer, "behindSeconds": &b.BehindSeconds, "pending": &b.Pending,
		"delivered": &b.Delivered, "subject": &b.Subject, "stream_seq": &b.StreamSeq, "published_at": &b.PublishedAt})
	return b, err
}

type loadListenerOld struct {
	At       time.Time
	Reported time.Time
	Age      time.Duration
	Window   time.Duration
}

func (l loadLine) listenerOld() (loadListenerOld, error) {
	o := loadListenerOld{At: l.Time}
	var age, window string
	if err := l.fields(map[string]any{"reported": &o.Reported, "age": &age, "window": &window}); err != nil {
		return o, err
	}
	var err error
	if o.Age, err = time.ParseDuration(age); err != nil {
		return o, fmt.Errorf("the idle release's age %q: %w", age, err)
	}
	if o.Window, err = time.ParseDuration(window); err != nil {
		return o, fmt.Errorf("the idle release's window %q: %w", window, err)
	}
	return o, nil
}

type loadRefresh struct {
	At       time.Time
	LockWait time.Duration
	Read     time.Duration
	Held     time.Duration
	Failed   bool
}

func (l loadLine) refresh() (loadRefresh, error) {
	r := loadRefresh{At: l.Time}
	err := l.fields(map[string]any{"lock_wait": &r.LockWait, "read": &r.Read, "held": &r.Held, "failed": &r.Failed})
	return r, err
}

type loadStage struct {
	At       time.Time
	Consumer string
	Fact     string
	Outcome  string
	Handler  time.Duration
	LockWait time.Duration
	TurnWait time.Duration
	Total    time.Duration
}

func (l loadLine) stage() (loadStage, error) {
	s := loadStage{At: l.Time}
	err := l.fields(map[string]any{"consumer": &s.Consumer, "fact": &s.Fact, "outcome": &s.Outcome,
		"handler": &s.Handler, "lock_wait": &s.LockWait, "turn_wait": &s.TurnWait, "total": &s.Total})
	return s, err
}

func dispatchStageHandlers(stages []loadStage, consumer, fact string, from, to time.Time) []time.Duration {
	var found []time.Duration
	for _, s := range stages {
		if s.Consumer != consumer || s.Fact != fact || s.Outcome != "applied" {
			continue
		}
		if !from.IsZero() && s.At.Before(from) {
			continue
		}
		if !to.IsZero() && s.At.After(to) {
			continue
		}
		found = append(found, s.Handler)
	}
	return found
}

func medianDuration(values []time.Duration) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	if len(sorted)%2 == 1 {
		return sorted[len(sorted)/2].Seconds()
	}
	return (sorted[len(sorted)/2-1].Seconds() + sorted[len(sorted)/2].Seconds()) / 2
}

type loadTurnHold struct {
	At       time.Time
	Fact     string
	Source   string
	EventID  string
	Held     time.Duration
	LockWait time.Duration
	Handlers []loadTurnHandler
	Settle   time.Duration
}

type loadTurnHandler struct {
	Handler string        `json:"handler"`
	Took    time.Duration `json:"took"`
}

func (l loadLine) turnHold() (loadTurnHold, error) {
	h := loadTurnHold{At: l.Time}
	err := l.fields(map[string]any{"fact": &h.Fact, "source": &h.Source, "event_id": &h.EventID, "held": &h.Held,
		"lock_wait": &h.LockWait, "handlers": &h.Handlers, "settle": &h.Settle})
	return h, err
}

// String names the hold for a TURNS line: the fact, its event, and its times in seconds.
func (h loadTurnHold) String() string {
	parts := []string{fmt.Sprintf("lock %.3fs", h.LockWait.Seconds())}
	for _, handler := range h.Handlers {
		parts = append(parts, fmt.Sprintf("%s %.3fs", handler.Handler, handler.Took.Seconds()))
	}
	parts = append(parts, fmt.Sprintf("settle %.3fs", h.Settle.Seconds()))
	return fmt.Sprintf("%s %s/%s at %s held %.3fs (%s)", h.Fact, h.Source, h.EventID, h.At.UTC().Format(time.RFC3339Nano), h.Held.Seconds(),
		strings.Join(parts, ", "))
}

func longestTurnHolds(holds []loadTurnHold, n int) []loadTurnHold {
	sorted := slices.Clone(holds)
	slices.SortStableFunc(sorted, func(a, b loadTurnHold) int { return cmp.Compare(b.Held, a.Held) })
	return sorted[:min(n, len(sorted))]
}

type loadConfirmFailure struct {
	At    time.Time
	Claim string
	Error string
}

func (l loadLine) confirmFailure() (loadConfirmFailure, error) {
	f := loadConfirmFailure{At: l.Time}
	err := l.fields(map[string]any{"claim": &f.Claim, "error": &f.Error})
	return f, err
}

func confirmationsSettled(unconfirmed []string, failures []loadConfirmFailure, booted, now time.Time) bool {
	failed := map[string]bool{}
	for _, f := range failures {
		if !f.At.After(booted) {
			continue
		}
		if f.At.After(now.Add(-5 * time.Second)) {
			return false
		}
		failed[f.Claim] = true
	}
	for _, claim := range unconfirmed {
		if !failed[claim] {
			return false
		}
	}
	return true
}

type loadRankRead struct {
	At       time.Time     `json:"at"`
	Ask      uint64        `json:"ask"`
	Asked    time.Time     `json:"asked"`
	Took     time.Time     `json:"took"`
	Fetch    time.Duration `json:"fetch"`
	Answered bool          `json:"answered"`
	Unread   string        `json:"unread,omitempty"`
	Taken    bool          `json:"taken"`
	Failures int           `json:"failures"`
	Backoff  time.Duration `json:"backoff"`
}

func (l loadLine) rankRead() (loadRankRead, error) {
	r := loadRankRead{At: l.Time}
	var fetchMs, backoffMs int64
	err := l.fields(map[string]any{"ask": &r.Ask, "asked": &r.Asked, "took": &r.Took, "fetch_ms": &fetchMs, "answered": &r.Answered,
		"unread": &r.Unread, "taken": &r.Taken, "failures": &r.Failures, "backoff_ms": &backoffMs})
	r.Fetch, r.Backoff = time.Duration(fetchMs)*time.Millisecond, time.Duration(backoffMs)*time.Millisecond
	return r, err
}

func (r loadRankRead) outcome() string {
	switch {
	case r.Taken:
		return "answer taken"
	case r.Answered:
		return fmt.Sprintf("answer not taken (failures %d, backoff %.3fs)", r.Failures, r.Backoff.Seconds())
	}
	return fmt.Sprintf("unread: %s (failures %d, backoff %.3fs)", r.Unread, r.Failures, r.Backoff.Seconds())
}

// String names the read: its ask, the ask's commit, the take, the fetch, the apply and the outcome.
func (r loadRankRead) String() string {
	return fmt.Sprintf("ask %d asked %s, taken %s, fetched in %.3fs, applied %s, %s", r.Ask, r.Asked.UTC().Format(time.RFC3339Nano),
		r.Took.UTC().Format(time.RFC3339Nano), r.Fetch.Seconds(), r.At.UTC().Format(time.RFC3339Nano), r.outcome())
}

func rankReadingAt(reads []loadRankRead, at time.Time) string {
	last, next := "none", "none"
	for _, r := range reads {
		if !r.At.After(at) {
			last = r.String()
			continue
		}
		next = fmt.Sprintf("%s, %.3fs after it", r, r.At.Sub(at).Seconds())
		break
	}
	return fmt.Sprintf("the last read before it: %s; the next read: %s", last, next)
}

type loadAskGap struct {
	Read  loadRankRead `json:"read"`
	Taken loadRankRead `json:"taken"`
}

// Gap is the time from the ask's commit to the apply of the taken read.
func (g loadAskGap) Gap() time.Duration { return g.Taken.At.Sub(g.Read.Asked) }

func askGaps(reads []loadRankRead) []loadAskGap {
	var gaps []loadAskGap
	taken := -1
	for n := len(reads) - 1; n >= 0; n-- {
		if reads[n].Taken {
			taken = n
		}
		if taken >= 0 {
			gaps = append(gaps, loadAskGap{Read: reads[n], Taken: reads[taken]})
		}
	}
	slices.Reverse(gaps)
	return gaps
}

func longestAskGaps(gaps []loadAskGap, n int) []loadAskGap {
	sorted := slices.Clone(gaps)
	slices.SortStableFunc(sorted, func(a, b loadAskGap) int { return cmp.Compare(b.Gap(), a.Gap()) })
	return sorted[:min(n, len(sorted))]
}

func admissionDiff(base, head json.RawMessage) string {
	var b, h any
	if json.Unmarshal(base, &b) != nil || json.Unmarshal(head, &h) != nil {
		return fmt.Sprintf("admission %s at the base, %s at the head", compactJSON(base), compactJSON(head))
	}
	var diffs []string
	collectJSONDiffs("admission", b, h, &diffs, 3)
	if len(diffs) == 0 {
		return fmt.Sprintf("admission %s at the base, %s at the head", compactJSON(base), compactJSON(head))
	}
	return strings.Join(diffs, ", ")
}

func compactJSON(raw json.RawMessage) string {
	var buf bytes.Buffer
	if json.Compact(&buf, raw) != nil {
		return strings.ReplaceAll(string(raw), "\n", " ")
	}
	return buf.String()
}

func compactValue(v any) string {
	encoded, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(encoded)
}

func collectJSONDiffs(path string, base, head any, out *[]string, limit int) {
	if len(*out) >= limit {
		return
	}
	bm, bok := base.(map[string]any)
	hm, hok := head.(map[string]any)
	if bok && hok {
		seen := map[string]bool{}
		var keys []string
		for k := range bm {
			seen[k] = true
			keys = append(keys, k)
		}
		for k := range hm {
			if !seen[k] {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			if len(*out) >= limit {
				return
			}
			bv, hasB := bm[k]
			hv, hasH := hm[k]
			switch {
			case !hasB:
				*out = append(*out, fmt.Sprintf("%s.%s: absent at the base, %s at the head", path, k, compactValue(hv)))
			case !hasH:
				*out = append(*out, fmt.Sprintf("%s.%s: %s at the base, absent at the head", path, k, compactValue(bv)))
			default:
				collectJSONDiffs(path+"."+k, bv, hv, out, limit)
			}
		}
		return
	}
	bs, bsok := base.([]any)
	hs, hsok := head.([]any)
	if bsok && hsok {
		for n := range max(len(bs), len(hs)) {
			if len(*out) >= limit {
				return
			}
			switch {
			case n >= len(bs):
				*out = append(*out, fmt.Sprintf("%s[%d]: absent at the base, %s at the head", path, n, compactValue(hs[n])))
			case n >= len(hs):
				*out = append(*out, fmt.Sprintf("%s[%d]: %s at the base, absent at the head", path, n, compactValue(bs[n])))
			default:
				collectJSONDiffs(fmt.Sprintf("%s[%d]", path, n), bs[n], hs[n], out, limit)
			}
		}
		return
	}
	cb, ch := compactValue(base), compactValue(head)
	if cb != ch {
		*out = append(*out, fmt.Sprintf("%s: %s at the base, %s at the head", path, cb, ch))
	}
}

type loadListed struct {
	Fact      string     `json:"fact"`
	Driven    time.Time  `json:"driven"`
	EventID   string     `json:"eventId,omitempty"`
	Processed time.Time  `json:"processed,omitzero"`
	Passes    []loadPass `json:"passes"`
}

func listedOwnPass(l loadListed) *loadPass {
	for n := range l.Passes {
		p := &l.Passes[n]
		if !p.Owed && (l.Processed.IsZero() || !p.Began.Before(l.Processed)) {
			return p
		}
	}
	return nil
}

func ownTransaction(l loadListed, passes []loadPass) string {
	own := listedOwnPass(l)
	if own == nil {
		if l.Processed.IsZero() {
			return l.Fact + " ran no pass of its own after it was driven"
		}
		return fmt.Sprintf("%s ran no pass of its own in its transaction, which began at %s", l.Fact, l.Processed.UTC().Format(time.RFC3339Nano))
	}
	from := l.Driven
	if !l.Processed.IsZero() {
		from = l.Processed
	}
	for _, p := range passes {
		if p.Owed && p.Began.After(from) && p.Began.Before(own.Ended()) {
			return fmt.Sprintf("an owed pass began between %s's transaction and its pass", l.Fact)
		}
	}
	return ""
}

type loadWaits struct {
	At       time.Time
	Issue    string
	Blockers []string
}

func (l loadLine) waits() (loadWaits, error) {
	w := loadWaits{At: l.Time}
	err := l.fields(map[string]any{"issue": &w.Issue, "blockers": &w.Blockers})
	return w, err
}

type loadOpenedRuns struct {
	At    time.Time
	Count int
}

func (l loadLine) openedRuns() (loadOpenedRuns, error) {
	o := loadOpenedRuns{At: l.Time}
	err := l.field("count", &o.Count)
	return o, err
}

type loadCutoverRepair struct {
	At        time.Time
	Count     int
	Duplicate bool
}

func (l loadLine) cutoverRepair() (loadCutoverRepair, error) {
	c := loadCutoverRepair{At: l.Time, Duplicate: strings.HasSuffix(l.Msg, loadCutoverDuplicate)}
	err := l.field("count", &c.Count)
	return c, err
}

type loadNotStored struct {
	At      time.Time
	EventID string
	Issue   string
	Project string
	Seq     int64
}

func (l loadLine) notStored() (loadNotStored, error) {
	n := loadNotStored{At: l.Time}
	err := l.fields(map[string]any{"event_id": &n.EventID, "issue": &n.Issue, "project": &n.Project, "seq": &n.Seq})
	return n, err
}

func notStoredResult(outcome, reason string, notStored int) (string, string) {
	if notStored == 0 {
		return outcome, reason
	}
	return "not-run", fmt.Sprintf("the daemon's log holds %d %q line(s), each a Dispatch event dropped unapplied; %s", notStored, loadNotStoredMsg, reason)
}

type loadLog struct {
	Passes        []loadPass
	OwedFailures  []loadOwedFailure
	Completions   []loadCompletion
	Behind        []loadBehind
	ListenerOld   []loadListenerOld
	Stages        []loadStage
	Refreshes     []loadRefresh
	TurnHolds     []loadTurnHold
	RankReads     []loadRankRead
	ConfirmFails  []loadConfirmFailure
	Waits         []loadWaits
	OpenedRuns    []loadOpenedRuns
	Repairs       []loadCutoverRepair
	NotStored     []loadNotStored
	Minutes       []loadMinuteReading
	Acks          []loadAckReading
	RankFallbacks int
	Other         int
}

func (g *loadLog) add(line loadLine) error {
	var err error
	switch line.Msg {
	case "trees: facts in flight over the last minute":
		var minute loadMinuteReading
		var consumers map[string]struct {
			PrefixLagSeconds *float64 `json:"prefixLagSeconds"`
		}
		if err = line.fields(map[string]any{"minute": &minute.Minute, "consumers": &consumers}); err != nil {
			break
		}
		minute.Consumers = make(map[string]float64, len(consumers))
		for name, consumer := range consumers {
			if consumer.PrefixLagSeconds == nil || *consumer.PrefixLagSeconds < 0 {
				return fmt.Errorf("minute line: invalid prefix lag for %s", name)
			}
			minute.Consumers[name] = *consumer.PrefixLagSeconds
		}
		g.Minutes = append(g.Minutes, minute)
	case "intake: rig acknowledgement":
		ack := loadAckReading{At: line.Time}
		if err = line.field("stream_seq", &ack.Sequence); err == nil {
			g.Acks = append(g.Acks, ack)
		}
	case loadPassMsg:
		var p loadPass
		if p, err = line.pass(); err == nil {
			g.Passes = append(g.Passes, p)
		}
	case loadOwedFailedMsg:
		var f loadOwedFailure
		if f, err = line.owedFailure(); err == nil {
			g.OwedFailures = append(g.OwedFailures, f)
		}
	case loadCompletionMsg:
		var c loadCompletion
		if c, err = line.completion(); err == nil {
			g.Completions = append(g.Completions, c)
		}
	case loadBehindMsg:
		var b loadBehind
		if b, err = line.behind(); err == nil {
			g.Behind = append(g.Behind, b)
		}
	case loadListenerOldMsg:
		var o loadListenerOld
		if o, err = line.listenerOld(); err == nil {
			g.ListenerOld = append(g.ListenerOld, o)
		}
	case loadStageMsg:
		var s loadStage
		if s, err = line.stage(); err == nil {
			g.Stages = append(g.Stages, s)
		}
	case loadRefreshMsg:
		var r loadRefresh
		if r, err = line.refresh(); err == nil {
			g.Refreshes = append(g.Refreshes, r)
		}
	case loadTurnHolderMsg:
		var h loadTurnHold
		if h, err = line.turnHold(); err == nil {
			g.TurnHolds = append(g.TurnHolds, h)
		}
	case loadRankReadMsg:
		var r loadRankRead
		if r, err = line.rankRead(); err == nil {
			g.RankReads = append(g.RankReads, r)
		}
	case loadConfirmFailedMsg:
		var f loadConfirmFailure
		if f, err = line.confirmFailure(); err == nil {
			g.ConfirmFails = append(g.ConfirmFails, f)
		}
	case loadWaitsMsg:
		var w loadWaits
		if w, err = line.waits(); err == nil {
			g.Waits = append(g.Waits, w)
		}
	case loadOpenedRunsMsg:
		var o loadOpenedRuns
		if o, err = line.openedRuns(); err == nil {
			g.OpenedRuns = append(g.OpenedRuns, o)
		}
	case loadNotStoredMsg:
		var n loadNotStored
		if n, err = line.notStored(); err == nil {
			g.NotStored = append(g.NotStored, n)
		}
	default:
		switch {
		case strings.HasPrefix(line.Msg, loadCutoverRepairMsg):
			var c loadCutoverRepair
			if c, err = line.cutoverRepair(); err == nil {
				g.Repairs = append(g.Repairs, c)
			}
		case strings.HasPrefix(line.Msg, loadRankFallbackMsg):
			g.RankFallbacks++
		default:
			g.Other++
		}
	}
	return err
}

func (g *loadLog) read(r io.Reader) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for scanner.Scan() {
		text := bytes.TrimSpace(scanner.Bytes())
		if len(text) == 0 || text[0] != '{' {
			g.Other++
			continue
		}
		line, err := readLoadLine(text)
		if err != nil {
			return err
		}
		if err := g.add(line); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func loadPushPayload(repo, branch, head string) map[string]string {
	return map[string]string{
		"kind": "push", "repo": repo, "ref": "refs/heads/" + branch, "after": head,
		"before": "before", "pusher": "author", "sender": "author",
		"head_subject": "Update branch", "commit_count": "1",
	}
}

var loadGitHubMixKinds = []string{"base_push", "comment", "default_branch_workflow", "issue", "issue_push", "job",
	"mention", "merge_group", "pull_request", "push_other", "review", "settlement", "workflow"}

func loadMixedGitHubEnvelope(kind string, n int, repo string) (string, map[string]string, error) {
	prefix := "notifications.github." + strings.ReplaceAll(strings.ReplaceAll(repo, ".", "_"), "/", ".") + "."
	number := strconv.Itoa(900000 + n)
	payload := map[string]string{"repo": repo}
	var subject string
	switch kind {
	case "workflow", "default_branch_workflow":
		subject = prefix + "workflow.ci_yaml.completed"
		if kind == "default_branch_workflow" {
			subject = prefix + "default_branch.workflow.ci_yaml.completed.push"
		}
		maps.Copy(payload, map[string]string{"kind": "workflow", "action": "completed", "workflow": "ci", "path": ".github/workflows/ci.yaml",
			"branch": "main", "head_branch": "main", "status": "completed", "conclusion": "success", "event": "push",
			"run_id": number, "run_attempt": "1", "head_sha": fmt.Sprintf("%040x", n+1)})
	case "job":
		subject = prefix + "job." + number + ".completed"
		maps.Copy(payload, map[string]string{"kind": "job", "run_id": number, "job_id": number, "name": "unit", "status": "completed",
			"conclusion": "success", "head_sha": fmt.Sprintf("%040x", n+1)})
	case "pull_request":
		subject = prefix + "pr." + number
		maps.Copy(payload, map[string]string{"kind": "pr", "action": "synchronize", "number": number, "head_ref": "feature/unrecorded",
			"head_repo": repo, "head_sha": fmt.Sprintf("%040x", n+1), "base_ref": "main", "title": "unrecorded", "author": "author"})
	case "review":
		subject = prefix + "pr." + number + ".review"
		maps.Copy(payload, map[string]string{"kind": "review", "action": "submitted", "number": number, "parent_kind": "pr", "state": "commented",
			"author": "reviewer", "commit_id": fmt.Sprintf("%040x", n+1), "head_sha": fmt.Sprintf("%040x", n+1), "review_id": number, "body": "review"})
	case "comment", "mention":
		subject = prefix + "pr." + number + "." + kind
		maps.Copy(payload, map[string]string{"kind": "comment", "action": "created", "number": number, "parent_kind": "pr", "author": "author", "body": "comment"})
	case "issue":
		subject = prefix + "issue." + number
		maps.Copy(payload, map[string]string{"kind": "issue", "action": "opened", "number": number, "title": "unrecorded", "author": "author"})
	case "merge_group":
		subject = prefix + "merge_group"
		maps.Copy(payload, map[string]string{"kind": "merge_group", "action": "checks_requested", "head_sha": fmt.Sprintf("%040x", n+1),
			"head_ref": "gh-readonly-queue/main/pr-1", "base_sha": fmt.Sprintf("%040x", n+2), "base_ref": "refs/heads/main"})
	case "push_other":
		subject = prefix + "push.tag.v" + number
		maps.Copy(payload, loadPushPayload(repo, "unused", fmt.Sprintf("%040x", n+1)))
		payload["ref"] = "refs/tags/v" + number
	default:
		return "", nil, fmt.Errorf("no envelope of GitHub mix kind %q names no seeded issue", kind)
	}
	return subject, payload, nil
}

func loadMixKind(shares map[string]float64, draw float64) string {
	kinds := slices.Sorted(maps.Keys(shares))
	for _, kind := range kinds {
		if draw -= shares[kind]; draw < 0 {
			return kind
		}
	}
	return kinds[len(kinds)-1]
}

type loadGitHubMix struct {
	From          time.Time          `json:"from"`
	To            time.Time          `json:"to"`
	Filters       []string           `json:"filters"`
	Queries       []string           `json:"queries"`
	Counts        map[string]int     `json:"counts"`
	SubjectCounts map[string]int     `json:"subjectCounts"`
	Total         int                `json:"total"`
	Shares        map[string]float64 `json:"shares"`
	Rate          float64            `json:"rate"`
	Source        string             `json:"source"`
}

func readGitHubMix(data []byte) (*loadGitHubMix, error) {
	var mix loadGitHubMix
	if err := json.Unmarshal(data, &mix); err != nil {
		return nil, fmt.Errorf("decode the GitHub mix: %w", err)
	}
	if mix.To.Sub(mix.From) != 24*time.Hour || len(mix.Filters) == 0 || len(mix.Queries) != 2 || mix.Total <= 0 || len(mix.Counts) == 0 {
		return nil, errors.New("the GitHub mix needs a 24-hour window, its subject filters, its two queries and a total above 0")
	}
	total := 0
	for kind, count := range mix.Counts {
		if !slices.Contains(loadGitHubMixKinds, kind) {
			return nil, fmt.Errorf("the GitHub mix names kind %q, which no publisher sends", kind)
		}
		if count <= 0 || math.Abs(mix.Shares[kind]-float64(count)/float64(mix.Total)) > 1e-9 {
			return nil, fmt.Errorf("the GitHub mix's count or share of %s is wrong", kind)
		}
		total += count
	}
	if total != mix.Total || len(mix.Shares) != len(mix.Counts) || math.Abs(mix.Rate-float64(total)/86400) > 1e-9 {
		return nil, errors.New("the GitHub mix's counts, total, shares and rate disagree")
	}
	return &mix, nil
}

type loadObservedEvent struct {
	ID, Source, Tree                                       string
	Sequence                                               uint64
	Fact                                                   bool
	Published, Committed, Acknowledged, Floor, ProcessedAt time.Time
}

func (e loadObservedEvent) completed() time.Time {
	if !e.Committed.IsZero() {
		return e.Committed
	}
	return e.Acknowledged
}

var loadHotTreeConsumers = []struct{ source, name string }{{"dispatch", "Dispatch"}, {"github", "GitHub"}, {"envoy", "wake"}}

func p99Of(durations []time.Duration) time.Duration {
	slices.Sort(durations)
	return durations[(99*len(durations)+99)/100-1]
}

func hotTreeFailures(events []loadObservedEvent, hot string, burstStart, burstEnd time.Time) ([]string, string) {
	var failures, unfinished []string
	other := map[string][]time.Duration{}
	var pooled []time.Duration
	hotCount, hotLate := 0, 0
	for _, event := range events {
		done := event.completed()
		if done.IsZero() {
			unfinished = append(unfinished, event.ID)
			continue
		}
		if event.Tree == hot && strings.HasPrefix(event.ID, "hot-") {
			hotCount++
			if done.After(burstEnd.Add(10 * time.Minute)) {
				hotLate++
			}
		} else if event.Fact && event.Tree != "" && event.Tree != hot && !event.Published.Before(burstStart) && event.Published.Before(burstEnd.Add(10*time.Minute)) {
			other[event.Source] = append(other[event.Source], done.Sub(event.Published))
			pooled = append(pooled, done.Sub(event.Published))
		}
	}
	if len(unfinished) > 0 {
		failures = append(failures, fmt.Sprintf("%d envelopes never completed, the first %s", len(unfinished), strings.Join(unfinished[:min(5, len(unfinished))], ", ")))
	}
	if hotLate > 0 {
		failures = append(failures, fmt.Sprintf("%d hot events completed more than 10 minutes after the burst", hotLate))
	}
	if hotCount == 0 {
		failures = append(failures, "no completed hot events")
	}
	for _, consumer := range loadHotTreeConsumers {
		durations := other[consumer.source]
		if len(durations) == 0 {
			failures = append(failures, fmt.Sprintf("the %s consumer had no fact of another tree in the window: UNKNOWN", consumer.name))
		} else if p99 := p99Of(durations); p99 > 10*time.Second {
			failures = append(failures, fmt.Sprintf("the %s consumer's other-tree p99 is %s", consumer.name, p99))
		}
	}
	context := "no fact of another tree in the window"
	if len(pooled) > 0 {
		context = fmt.Sprintf("the pooled other-tree p99 is %s", p99Of(pooled))
	}
	return failures, context
}

type loadMinuteReading struct {
	Minute    time.Time
	Consumers map[string]float64
}

type loadAckReading struct {
	At       time.Time
	Sequence uint64
}

type loadPendingReading struct {
	At       time.Time
	Consumer string
	Pending  uint64
	Age      float64
	Error    string
}

const (
	loadMeasuredScale           = 1
	loadMeasuredLiveIssuesSleep = 0.158
	loadMeasuredPassReadSleep   = 1.5
)

func loadMeasuredShapeRefusal(scale, liveIssuesSleep, passReadSleep float64) string {
	if scale != loadMeasuredScale || liveIssuesSleep != loadMeasuredLiveIssuesSleep || passReadSleep != loadMeasuredPassReadSleep {
		return fmt.Sprintf("the run's scale %g, Y %gs and X %gs are not the Verification's %g, %gs and %gs", scale, liveIssuesSleep, passReadSleep,
			float64(loadMeasuredScale), loadMeasuredLiveIssuesSleep, loadMeasuredPassReadSleep)
	}
	return ""
}

func loadMixRateRefusal(stated, mixRate, factor float64) string {
	want := factor * mixRate
	if math.Abs(stated-want) > 1e-9*max(1, want) {
		return fmt.Sprintf("the stated GitHub rate %.6f/s is not %g times the measured mix's %.6f/s", stated, factor, mixRate)
	}
	return ""
}

func judgeNineX(start, end time.Time, minutes []loadMinuteReading, readings []loadPendingReading, consumers []string) (string, string) {
	if len(consumers) == 0 {
		return "not-run", "no consumers"
	}
	lagFrom, pendingFrom := start.Add(5*time.Minute), start.Add(10*time.Minute)
	var failed, pendingFailed, unknown, notes, read []string
	for _, consumer := range consumers {
		var first, last, firstOver *loadPendingReading
		covered := map[int]bool{}
		over, judged, worst := 0, 0, 0.0
		for n := range readings {
			sample := &readings[n]
			if sample.Consumer != consumer {
				continue
			}
			if sample.Error != "" {
				if !sample.At.Before(lagFrom) {
					unknown = append(unknown, fmt.Sprintf("JetStream read of %s at %s failed: %s", consumer, sample.At.UTC().Format(time.RFC3339), sample.Error))
				}
				continue
			}
			if !sample.At.Before(lagFrom) {
				judged++
				covered[int(sample.At.Sub(start)/time.Minute)] = true
				worst = max(worst, sample.Age)
				if sample.Age > 10 {
					over++
					if firstOver == nil || sample.At.Before(firstOver.At) {
						firstOver = sample
					}
				}
			}
			if !sample.At.Before(pendingFrom) {
				if first == nil || sample.At.Before(first.At) {
					first = sample
				}
				if last == nil || sample.At.After(last.At) {
					last = sample
				}
			}
		}
		for minute := int(lagFrom.Sub(start) / time.Minute); start.Add(time.Duration(minute+1)*time.Minute).Compare(end) <= 0; minute++ {
			if !covered[minute] {
				unknown = append(unknown, fmt.Sprintf("no JetStream read of %s between minute %d and %d", consumer, minute, minute+1))
			}
		}
		switch {
		case firstOver != nil:
			failed = append(failed, fmt.Sprintf("%s %.3fs behind at %s (%d of %d reads above 10 s)", consumer, firstOver.Age, firstOver.At.UTC().Format(time.RFC3339), over, judged))
		case judged > 0:
			read = append(read, fmt.Sprintf("%s at most %.3fs behind", consumer, worst))
		}
		switch {
		case first == nil || last.At.Before(end):
			unknown = append(unknown, "pending of "+consumer+" was not read at minute 10 and at the end")
		case last.Pending > first.Pending:
			pendingFailed = append(pendingFailed, fmt.Sprintf("%s pending grew %d -> %d", consumer, first.Pending, last.Pending))
		default:
			read = append(read, fmt.Sprintf("%s pending %d -> %d", consumer, first.Pending, last.Pending))
		}
	}
	byMinute := make(map[time.Time]loadMinuteReading, len(minutes))
	for _, minute := range minutes {
		byMinute[minute.Minute.UTC()] = minute
	}
	firstMinute := lagFrom.Truncate(time.Minute)
	if firstMinute.Before(lagFrom) {
		firstMinute = firstMinute.Add(time.Minute)
	}
	missing := 0
	for at := firstMinute.UTC(); at.Add(time.Minute).Compare(end) <= 0; at = at.Add(time.Minute) {
		minute, ok := byMinute[at]
		if !ok {
			missing++
			continue
		}
		for _, consumer := range consumers {
			lag, ok := minute.Consumers[consumer]
			switch {
			case !ok:
				notes = append(notes, "prefixLagSeconds (context): the minute line of "+at.Format(time.RFC3339)+" names no "+consumer)
			case lag > 10:
				notes = append(notes, fmt.Sprintf("prefixLagSeconds (context): %s %.3fs at %s", consumer, lag, at.Format(time.RFC3339)))
			}
		}
	}
	if missing > 0 {
		notes = append(notes, fmt.Sprintf("prefixLagSeconds (context): %d minute lines missing after minute 5", missing))
	}
	failed = append(failed, pendingFailed...)
	reason := func(parts ...string) string {
		parts = append(parts, notes...)
		if len(read) > 0 {
			parts = append(parts, strings.Join(read, ", "))
		}
		return strings.Join(parts, "; ")
	}
	switch {
	case len(failed) > 0:
		return "fail", reason(append(failed, unknown...)...)
	case len(unknown) > 0:
		return "not-run", reason(unknown...)
	}
	return "pass", reason()
}

func readLoadConsumers(body []byte) ([]api.ConsumerLagView, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var state struct {
			Consumers *[]api.ConsumerLagView `json:"consumers"`
		}
		if err := json.Unmarshal(trimmed, &state); err != nil {
			return nil, fmt.Errorf("decode the state's consumers: %w", err)
		}
		if state.Consumers == nil {
			return nil, errors.New("the state has no consumers member")
		}
		return *state.Consumers, nil
	}
	var consumers []api.ConsumerLagView
	if err := json.Unmarshal(trimmed, &consumers); err != nil {
		return nil, fmt.Errorf("decode the consumers: %w", err)
	}
	return consumers, nil
}

type loadStatement struct {
	Calls     int64
	TotalTime time.Duration
	Rows      int64
	Query     string
}

const loadStatementsQuery = "select calls, total_exec_time, rows, query from pg_stat_statements where query like '%from issues%' order by calls desc"

const liveIssuesMark = "key in (select issue from slots)"

func liveIssuesStatement(rows []loadStatement) (loadStatement, error) {
	var found []loadStatement
	for _, row := range rows {
		if strings.Contains(row.Query, liveIssuesMark) {
			found = append(found, row)
		}
	}
	if len(found) != 1 {
		return loadStatement{}, fmt.Errorf("%d statements hold %q, want the one live records read", len(found), liveIssuesMark)
	}
	return found[0], nil
}

type loadMix struct {
	Classes map[string]float64 `json:"classShares"`
	Rate    float64            `json:"ratePerSecond"`
}

func readLoadMix(raw []byte) (loadMix, error) {
	var mix loadMix
	if err := json.Unmarshal(raw, &mix); err != nil {
		return mix, fmt.Errorf("decode the event mix: %w", err)
	}
	total := 0.0
	for class, share := range mix.Classes {
		if share <= 0 {
			return mix, fmt.Errorf("the event mix gives class %s the share %v", class, share)
		}
		total += share
	}
	if len(mix.Classes) == 0 || total < 0.999 || total > 1.001 || mix.Rate <= 0 {
		return mix, fmt.Errorf("the event mix's %d class shares sum to %v at a rate of %v a second, want a sum of 1 and a rate", len(mix.Classes), total, mix.Rate)
	}
	return mix, nil
}

func loadFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "admission-load", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	return raw
}

func noticeOf(p listenerPublish, project string) string {
	if p.Topic != notify.RoleTopicPrefix+string(claim.ControllerToken(project)) {
		return ""
	}
	var named struct {
		Kind  string `json:"kind"`
		Issue string `json:"issue"`
	}
	if json.Unmarshal([]byte(p.Payload), &named) == nil && named.Kind != "" {
		return named.Kind + " " + named.Issue
	}
	return p.Topic
}
