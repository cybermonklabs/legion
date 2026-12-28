package main

import (
	"cmp"
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"
)

const (
	verdictSimDay       = 24 * time.Hour
	verdictSimHeldLabel = "merge-window:held"
	verdictSimAppID     = 5341240
	verdictSimGap       = 15 * time.Minute
	verdictSimBudget    = 20 * time.Second
	verdictSimLateRead  = 2*verdictSimDay + 2*time.Hour
)

type verdictSimBehavior uint64

const (
	verdictSimSnapshotLag verdictSimBehavior = 1 << iota
	verdictSimCommitLag
	verdictSimSendLag
	verdictSimFailedDecide
	verdictSimLateFill
	verdictSimFailedFill
	verdictSimHiddenCloser
	verdictSimPendingRows
	verdictSimSameSecond
	verdictSimGitHubTruncation
	verdictSimTwoPulls
	verdictSimAppSuccess
	verdictSimAppNoOp
	verdictSimAppReject
	verdictSimAppTimeout
	verdictSimTimeoutAppliesEarly
	verdictSimTimeoutAppliesLate
	verdictSimTimeoutNeverApplies
	verdictSimInsertLag
	verdictSimMissingInsert
	verdictSimHumanHeld
	verdictSimHumanOther
	verdictSimHumanReversal
	verdictSimUnnamed
	verdictSimPeerGap
	verdictSimHeadChange
	verdictSimMissingDelivery
	verdictSimSourceTimeOffset
	verdictSimReadDuringHistory
	verdictSimMidnight
	verdictSimReadCutoff
	verdictSimUnreadLabels
	verdictSimRecordedWrites
	verdictSimInsertSecondCollision
	verdictSimWorkerHandoff
)

type verdictSimOptions struct {
	Disable                                     verdictSimBehavior
	GitHubOffset, ProcessOffset, DatabaseOffset time.Duration
}

func (o verdictSimOptions) allows(behavior verdictSimBehavior) bool {
	return o.Disable&behavior == 0
}

type verdictSimKey struct {
	Number    int
	DecidedAt time.Time
}

type verdictSimStatus string

const (
	verdictSimMet     verdictSimStatus = "met"
	verdictSimMissed  verdictSimStatus = "missed"
	verdictSimUnknown verdictSimStatus = "unknown"
)

type verdictSimOutcome struct {
	Status verdictSimStatus
	Reason string
	InDay  bool
}

type verdictSimulation struct {
	Record         verdictTimeRecord
	Truth          map[verdictSimKey]verdictSimOutcome
	GitHubReadAt   time.Time
	DispatchReadAt time.Time
}

type verdictSimPull struct {
	ref, initialHead, head string
	held, other            bool
	last, recorded         int
}

type verdictSimDecision struct {
	pull           int
	at, until      time.Duration
	head, verdict  string
	peer, repeated bool
}

func (d verdictSimDecision) wantsHeld() bool {
	return d.verdict == "held"
}

func (d verdictSimDecision) inGap() bool {
	return d.peer && d.at < d.until
}

type verdictSimRow struct {
	wire                                    journalRow
	arrival, commit, sampled, sampledOffset time.Duration
	decision                                int
	trigger                                 int
	filled                                  bool
}

type verdictSimReply uint8

const (
	verdictSimAccept verdictSimReply = iota
	verdictSimReject
	verdictSimApplyBeforeTimeout
	verdictSimApplyAfterTimeout
	verdictSimNeverApply
)

type verdictSimPlan struct {
	verdict      string
	peer         bool
	unreadLabels bool
	reply        verdictSimReply
	applyAfter   time.Duration
	sourceOffset time.Duration
	unnamed      bool
	loseInsert   bool
}

type verdictSimRequest struct {
	pull               int
	sent, inserted     time.Duration
	head               string
	add, changed, lost bool
	reply              verdictSimReply
}

type verdictSimActor uint8

const (
	verdictSimPerson verdictSimActor = iota
	verdictSimBot
	verdictSimOtherApp
	verdictSimUnidentified
)

type verdictSimMutation struct {
	at, delivery, sourceOffset time.Duration
	pull, request              int
	label                      string
	actor                      verdictSimActor
	add, unnamed               bool
	missingDelivery            bool
}

type verdictSimPush struct {
	at       time.Duration
	activity repoActivity
}

type verdictSimPass struct {
	sampled, committed time.Duration
	decisions          []verdictSimDecision
}

type verdictSimHistory struct {
	day          time.Time
	options      verdictSimOptions
	pulls        []verdictSimPull
	decisions    []verdictSimDecision
	passes       []verdictSimPass
	recordPasses bool
	rows         []verdictSimRow
	requests     []verdictSimRequest
	queued       []verdictSimMutation
	mutations    []verdictSimMutation
	pushes       []verdictSimPush
}

func newVerdictSimHistory(options verdictSimOptions, count int) verdictSimHistory {
	h := verdictSimHistory{
		day:     time.Date(2026, time.December, 7, 0, 0, 0, 0, time.UTC),
		options: options,
		pulls:   make([]verdictSimPull, count),
	}
	for i := range h.pulls {
		ref := "topic-" + strconv.Itoa(i+1)
		h.pulls[i] = verdictSimPull{ref: ref, initialHead: ref + "-initial", head: ref + "-initial"}
	}
	return h
}

func (h *verdictSimHistory) gitHub(at time.Duration) time.Time {
	t := h.day.Add(at + h.options.GitHubOffset)
	if h.options.allows(verdictSimGitHubTruncation) {
		t = t.Truncate(time.Second)
	}
	return t
}

func (h *verdictSimHistory) process(at time.Duration) time.Time {
	return h.day.Add(at + h.options.ProcessOffset)
}

func (h *verdictSimHistory) database(at time.Duration) time.Time {
	return h.day.Add(at + h.options.DatabaseOffset)
}

func (h *verdictSimHistory) source(pull int, at time.Time, arrival time.Duration, source, kind, id string, trigger int) {
	row := verdictSimRow{
		wire: journalRow{Number: pull + 1, Head: h.pulls[pull].head, Kind: kind,
			Source: source, SourceID: id, EventAt: at, Holders: []pullHead{}},
		arrival: arrival,
		trigger: trigger,
	}
	if trigger > 0 {
		for i, seen := range h.rows {
			if seen.wire.Number == row.wire.Number && seen.wire.Head == row.wire.Head &&
				seen.wire.Source == source && seen.wire.Kind == kind && seen.wire.SourceID == id && seen.wire.EventAt.Equal(at) {
				if arrival < seen.arrival {
					h.rows[i] = row
				}
				return
			}
		}
	}
	h.rows = append(h.rows, row)
}

func (h *verdictSimHistory) rank(pull int, at time.Duration) {
	h.advance(at)
	h.source(pull, h.database(at), at, "dispatch", "rank", strconv.Itoa(len(h.rows)+1), 0)
}

func (h *verdictSimHistory) push(pull int, at time.Duration) {
	h.advance(at)
	p := &h.pulls[pull]
	after := p.ref + "-push-" + strconv.Itoa(len(h.pushes)+1)
	h.pushes = append(h.pushes, verdictSimPush{at, repoActivity{
		ID: int64(len(h.pushes) + 1), Before: p.head, After: after, Ref: "refs/heads/" + p.ref,
		Timestamp: h.gitHub(at), ActivityType: "push",
	}})
	p.head = after
	h.source(pull, h.gitHub(at), at, "github", "push", after, 0)
}

func (h *verdictSimHistory) schedule(m verdictSimMutation) time.Duration {
	if m.request > 0 {
		m.actor = verdictSimBot
	}
	if !h.options.allows(verdictSimSameSecond) {
		for {
			occupied := func(other verdictSimMutation) bool {
				return other.pull == m.pull && h.gitHub(other.at).Truncate(time.Second).Equal(h.gitHub(m.at).Truncate(time.Second))
			}
			if !slices.ContainsFunc(h.mutations, occupied) && !slices.ContainsFunc(h.queued, occupied) {
				break
			}
			m.at += time.Second
		}
	}
	h.queued = append(h.queued, m)
	return m.at
}

func (m verdictSimMutation) kind() string {
	if m.add {
		return "labeled"
	}
	return "unlabeled"
}

func (h *verdictSimHistory) advance(at time.Duration) {
	slices.SortStableFunc(h.queued, func(a, b verdictSimMutation) int { return cmp.Compare(a.at, b.at) })
	for len(h.queued) > 0 && h.queued[0].at <= at {
		m := h.queued[0]
		h.queued = h.queued[1:]
		p := &h.pulls[m.pull]
		state := &p.held
		if m.label != verdictSimHeldLabel {
			state = &p.other
		}
		if m.request == 0 && m.label == verdictSimHeldLabel && !h.options.allows(verdictSimHumanReversal) {
			last := slices.IndexFunc(h.mutations, func(previous verdictSimMutation) bool {
				return previous.pull == m.pull && previous.label == verdictSimHeldLabel && previous.request == 0
			})
			if last >= 0 && m.add != h.mutations[last].add {
				continue
			}
		}
		if *state == m.add {
			if m.request > 0 && !h.options.allows(verdictSimAppNoOp) {
				r := &h.requests[m.request-1]
				if r.reply == verdictSimAccept {
					r.reply = verdictSimReject
				}
			}
			continue
		}
		*state = m.add
		if m.request > 0 {
			h.requests[m.request-1].changed = true
		}
		h.mutations = append(h.mutations, m)
		if !m.missingDelivery || !h.options.allows(verdictSimMissingDelivery) {
			h.source(m.pull, h.gitHub(m.at+m.sourceOffset), m.at+m.delivery, "github", m.kind(), "", len(h.mutations))
		}
	}
}

func (h *verdictSimHistory) person(pull int, at time.Duration, label string, add, unnamed bool, delivery, sourceOffset time.Duration, missing bool) {
	h.schedule(verdictSimMutation{
		at: at, delivery: delivery, sourceOffset: sourceOffset, pull: pull, label: label,
		add: add, unnamed: unnamed, missingDelivery: missing,
	})
}

func (h *verdictSimHistory) fillRow(row *verdictSimRow, slot int, at, commit time.Duration, changed bool) {
	row.filled, row.sampled, row.commit = true, at, commit
	row.sampledOffset = h.options.ProcessOffset
	if slot > 0 && h.decisions[slot-1].head == row.wire.Head {
		row.decision = slot
		row.wire.Changed = changed
	}
}

func (h *verdictSimHistory) fill(at time.Duration, fail bool) {
	h.advance(at)
	if fail {
		return
	}
	var slots [2]int
	for i := range h.rows {
		row := &h.rows[i]
		if row.filled || row.arrival > at {
			continue
		}
		pull := row.wire.Number - 1
		if slots[pull] == 0 && h.pulls[pull].recorded > 0 {
			d := h.decisions[h.pulls[pull].recorded-1]
			if d.head == row.wire.Head {
				d.at, d.repeated = at, true
				h.decisions = append(h.decisions, d)
				slots[pull] = len(h.decisions)
			}
		}
		h.fillRow(row, slots[pull], at, at, false)
	}
}

func (h *verdictSimHistory) pass(snapshot, sampleLag, commitLag, sendLag, insertLag time.Duration, fail bool, plans []verdictSimPlan) time.Duration {
	h.advance(snapshot)
	var held [2]bool
	var heads [2]string
	for pull, p := range h.pulls {
		held[pull], heads[pull] = p.held, p.head
	}
	at := snapshot + sampleLag
	commit := at + commitLag
	h.advance(commit)
	var judged [2]verdictSimDecision
	for pull, plan := range plans {
		p := &h.pulls[pull]
		d := verdictSimDecision{pull: pull, at: at, head: heads[pull], verdict: plan.verdict, peer: plan.peer}
		if plan.peer {
			d.until = at + verdictSimGap
			if p.recorded > 0 {
				previous := h.decisions[p.recorded-1]
				if previous.peer && previous.head == d.head {
					d.until = previous.until
				}
			}
		}
		prior := verdictSimDecision{verdict: "free"}
		if p.recorded > 0 {
			prior = h.decisions[p.recorded-1]
		}
		if p.last > 0 {
			previous := h.decisions[p.last-1]
			d.repeated = previous.head == d.head && previous.verdict == d.verdict
		}
		h.decisions = append(h.decisions, d)
		judged[pull] = d
		p.last = len(h.decisions)
		if !fail {
			p.recorded = p.last
			peerChanged := (prior.peer || d.peer) && (prior.head != d.head || prior.verdict != d.verdict || prior.until != d.until || prior.inGap() != d.inGap())
			changed := d.verdict != prior.verdict || peerChanged
			matched := false
			for i := range h.rows {
				row := &h.rows[i]
				if row.wire.Number == pull+1 && !row.filled && row.arrival <= snapshot {
					h.fillRow(row, p.last, at, commit, changed)
					matched = matched || row.decision != 0
				}
			}
			if peerChanged && !matched {
				h.rows = append(h.rows, verdictSimRow{
					wire: journalRow{Number: pull + 1, Head: d.head, Kind: "peer_read_decision", Source: "dispatch",
						SourceID: strconv.Itoa(p.last), EventAt: h.process(at), Changed: true, Holders: []pullHead{}},
					arrival: commit, commit: commit, sampled: at, sampledOffset: h.options.ProcessOffset, decision: p.last, filled: true,
				})
			}
		}
	}
	if !fail && h.recordPasses {
		h.passes = append(h.passes, verdictSimPass{sampled: at, committed: commit, decisions: slices.Clone(judged[:len(plans)])})
	}
	return h.writeBatch(commit+sendLag, insertLag, held[:len(plans)], judged[:len(plans)], plans)
}

func (h *verdictSimHistory) writeBatch(batch, insertLag time.Duration, held []bool, decisions []verdictSimDecision, plans []verdictSimPlan) time.Duration {
	firstRequest := len(h.requests)
	finished := batch
	for pull, d := range decisions {
		plan := plans[pull]
		if plan.unreadLabels || held[pull] == d.wantsHeld() || (d.peer && batch < d.until) {
			continue
		}
		if plan.reply == verdictSimAccept && !h.options.allows(verdictSimAppSuccess) {
			plan.reply = verdictSimReject
		}
		sent := batch + time.Duration(pull)*time.Millisecond
		apply := sent + plan.applyAfter
		answer := apply + 20*time.Millisecond
		switch plan.reply {
		case verdictSimApplyBeforeTimeout, verdictSimNeverApply:
			answer = batch + verdictSimBudget
		case verdictSimApplyAfterTimeout:
			answer = batch + verdictSimBudget
			apply = answer + plan.applyAfter
		}
		h.requests = append(h.requests, verdictSimRequest{
			pull: pull, sent: sent, head: d.head, add: d.wantsHeld(), reply: plan.reply, lost: plan.loseInsert,
		})
		if plan.reply != verdictSimReject && plan.reply != verdictSimNeverApply {
			appliedAt := h.schedule(verdictSimMutation{
				at: apply, delivery: 120 * time.Millisecond, pull: pull, request: len(h.requests),
				label: verdictSimHeldLabel, add: d.wantsHeld(), sourceOffset: plan.sourceOffset, unnamed: plan.unnamed,
			})
			if plan.reply == verdictSimAccept {
				answer = appliedAt + 20*time.Millisecond
			}
		}
		finished = max(finished, answer)
	}
	h.advance(finished)
	for i := firstRequest; i < len(h.requests); i++ {
		finished += insertLag
		h.requests[i].inserted = finished
	}
	return finished
}

func (h *verdictSimHistory) truth(row verdictSimRow, githubRead time.Duration) verdictSimOutcome {
	d := h.decisions[row.decision-1]
	end := time.Duration(1<<63 - 1)
	endsAtDecision := false
	if d.inGap() {
		end = d.until
	}
	for _, next := range h.decisions[row.decision:] {
		if next.pull == d.pull && next.at > d.at && (d.inGap() || next.inGap() || next.head != d.head || next.wantsHeld() != d.wantsHeld()) {
			if next.at < end {
				end, endsAtDecision = next.at, true
			}
			break
		}
	}
	beforeClose := func(at time.Duration) bool { return at < end || (endsAtDecision && at == end) }
	if d.inGap() {
		status := verdictSimMet
		for _, m := range h.mutations {
			if m.pull != d.pull || m.label != verdictSimHeldLabel || m.request == 0 || m.at <= d.at || !beforeClose(m.at) {
				continue
			}
			request := h.requests[m.request-1]
			if request.sent < d.at && request.reply == verdictSimApplyAfterTimeout {
				return verdictSimOutcome{Status: verdictSimUnknown, Reason: "S2"}
			}
			status = verdictSimMissed
		}
		return verdictSimOutcome{Status: status}
	}
	state := false
	repair := false
	for _, m := range h.mutations {
		if m.pull != d.pull || m.label != verdictSimHeldLabel {
			continue
		}
		if m.at <= d.at {
			state = m.add
		} else if beforeClose(m.at) && m.at <= githubRead && m.request > 0 && m.add == d.wantsHeld() {
			repair = true
		}
	}
	if state == d.wantsHeld() && d.repeated && row.trigger > 0 {
		tamper := h.mutations[row.trigger-1]
		if tamper.request == 0 && tamper.label == verdictSimHeldLabel && tamper.add != state {
			for _, m := range h.mutations[row.trigger:] {
				if m.at > d.at {
					break
				}
				if m.pull == d.pull && m.label == verdictSimHeldLabel {
					if m.actor == verdictSimPerson || m.actor == verdictSimUnidentified {
						return verdictSimOutcome{Status: verdictSimUnknown, Reason: "S1"}
					}
					break
				}
			}
		}
	}
	if state == d.wantsHeld() || repair {
		return verdictSimOutcome{Status: verdictSimMet}
	}
	return verdictSimOutcome{Status: verdictSimMissed}
}

func (h *verdictSimHistory) collect(githubRead, dispatchRead time.Duration) verdictSimulation {
	h.advance(time.Duration(1<<63 - 1))
	output := verdictSimulation{
		Record: verdictTimeRecord{Repo: "example/widget", Day: h.day.Format(time.DateOnly),
			Decisions: []journalRow{}, LabelWrites: []labelWrite{}, PullRequests: make([]dayPull, len(h.pulls))},
		Truth:          make(map[verdictSimKey]verdictSimOutcome),
		GitHubReadAt:   h.day.Add(githubRead),
		DispatchReadAt: h.day.Add(dispatchRead),
	}
	output.Record.SourceManifest = []verdictManifestEvent{{Source: "github", Kind: "main_push", Head: "main", At: h.day}}
	r := &output.Record
	for i, p := range h.pulls {
		r.PullRequests[i] = dayPull{Number: i + 1, Head: p.initialHead, HeadRef: p.ref,
			CreatedAt: h.gitHub(-2 * verdictSimDay), IssueEvents: []issueEvent{}}
	}
	for _, push := range h.pushes {
		if push.at > githubRead {
			break
		}
		r.Activity = append(r.Activity, push.activity)
		for i := range r.PullRequests {
			p := &r.PullRequests[i]
			if push.activity.Ref == "refs/heads/"+p.HeadRef {
				p.Head = push.activity.After
			}
		}
	}
	for _, m := range h.mutations {
		stamp := h.gitHub(m.at)
		if stamp.Format(time.DateOnly) == r.Day {
			r.SourceManifest = append(r.SourceManifest, verdictManifestEvent{
				Source: "github", Number: m.pull + 1, Head: h.pulls[m.pull].initialHead, Kind: m.kind(), At: stamp,
			})
		}
	}
	for i, m := range h.mutations {
		if m.at > githubRead {
			break
		}
		e := issueEvent{ID: int64(i + 1), Event: m.kind(), CreatedAt: h.gitHub(m.at)}
		if !m.unnamed {
			e.Label = &struct {
				Name string `json:"name"`
			}{m.label}
		}
		switch m.actor {
		case verdictSimBot:
			e.App = &struct {
				ID int64 `json:"id"`
			}{verdictSimAppID}
		case verdictSimOtherApp:
			e.App = &struct {
				ID int64 `json:"id"`
			}{999}
		case verdictSimUnidentified:
			e.App = &struct {
				ID int64 `json:"id"`
			}{}
		}
		p := &r.PullRequests[m.pull]
		p.IssueEvents = append(p.IssueEvents, e)
	}
	from, end, cutoff := h.day.Add(-verdictSimDay), h.day.Add(verdictSimDay), h.day.Add(2*verdictSimDay)
	for _, row := range h.rows {
		wire := row.wire
		if row.arrival > dispatchRead || wire.EventAt.Before(from) || !wire.EventAt.Before(cutoff) {
			continue
		}
		if row.filled && row.commit <= dispatchRead {
			sampled := h.day.Add(row.sampled + row.sampledOffset)
			wire.DecidedAt = &sampled
			if row.decision > 0 {
				d := h.decisions[row.decision-1]
				wire.Verdict, wire.Mergeable = d.verdict, "MERGEABLE"
				if d.peer {
					until := h.day.Add(d.until + row.sampledOffset)
					wire.PeerReadUntil = &until
				}
				key := verdictSimKey{Number: wire.Number, DecidedAt: sampled}
				outcome := h.truth(row, githubRead)
				prior := output.Truth[key]
				outcome.InDay = prior.InDay || (!wire.EventAt.Before(h.day) && wire.EventAt.Before(end))
				if prior.Reason != "" {
					outcome.Status, outcome.Reason = prior.Status, prior.Reason
				}
				output.Truth[key] = outcome
			}
		} else {
			if !h.options.allows(verdictSimPendingRows) {
				continue
			}
			wire.Changed = false
		}
		r.Decisions = append(r.Decisions, wire)
	}
	slices.SortStableFunc(r.Decisions, func(a, b journalRow) int { return a.EventAt.Compare(b.EventAt) })
	for _, request := range h.requests {
		written := h.database(request.inserted)
		if request.lost || request.inserted > dispatchRead+250*time.Millisecond || written.Before(from) || !written.Before(cutoff) {
			continue
		}
		action, outcome := "remove", "written"
		if request.add {
			action = "add"
		}
		switch request.reply {
		case verdictSimAccept:
			if !request.add && !request.changed {
				outcome = "absent"
			}
		case verdictSimReject:
			outcome = "failed"
		default:
			outcome = "unknown"
		}
		r.LabelWrites = append(r.LabelWrites, labelWrite{Number: request.pull + 1, Head: request.head,
			Action: action, WrittenAt: written, Outcome: outcome})
	}
	return output
}

type verdictSimCloserKind uint8

const (
	verdictSimCommittedCloser verdictSimCloserKind = iota
	verdictSimRolledBackCloser
	verdictSimInFlightCloser
	verdictSimNoCloser
)

func simulateRecordedVerdictCloser(kind verdictSimCloserKind) (verdictSimulation, time.Time) {
	h := newVerdictSimHistory(verdictSimOptions{}, 1)
	h.recordPasses = true
	start := 12 * time.Hour
	h.rank(0, start-30*time.Second)
	h.pass(start-30*time.Second, 0, time.Second, 0, 0, false, []verdictSimPlan{
		{verdict: "held", applyAfter: 500 * time.Millisecond},
	})
	h.rank(0, start)
	finished := h.pass(start, 0, time.Second, 0, 0, false, []verdictSimPlan{
		{verdict: "free", reply: verdictSimApplyAfterTimeout, applyAfter: 30 * time.Second, loseInsert: true},
	})
	closerAt := finished + 2*time.Second
	switch kind {
	case verdictSimInFlightCloser:
		h.pass(closerAt, 0, 2*time.Minute, 0, 0, false, []verdictSimPlan{{verdict: "held"}})
	case verdictSimCommittedCloser, verdictSimRolledBackCloser:
		h.pass(closerAt, 0, time.Second, 0, 0, kind == verdictSimRolledBackCloser, []verdictSimPlan{{verdict: "held"}})
	}
	if kind != verdictSimInFlightCloser {
		h.pass(start+90*time.Second, 0, time.Second, 0, 0, false, []verdictSimPlan{{verdict: "free"}})
	}
	return h.collectWithPasses(start + 2*time.Minute), h.process(start)
}

func (h *verdictSimHistory) collectWithPasses(read time.Duration) verdictSimulation {
	sim := h.collect(read, read)
	page := verdictPassPage{Number: 1, ObservedAt: h.database(read)}
	var previous int64
	for i, committed := range h.passes {
		if committed.committed > read {
			break
		}
		id := int64((i + 1) * 2)
		pass := verdictPass{
			ID: id, Previous: previous, Input: "fingerprint-" + strconv.Itoa(i+1), DecidedAt: h.process(committed.sampled),
			RecordedAt: h.database(committed.committed - time.Millisecond), DecisionCount: new(int64(len(committed.decisions))), Complete: true,
		}
		for _, d := range committed.decisions {
			if d.pull == 0 {
				pass.Decision = &verdictPassDecision{Head: d.head, Verdict: d.verdict, Holders: []pullHead{}, Mergeable: "MERGEABLE"}
				if d.peer {
					until := h.process(d.until)
					pass.Decision.PeerReadUntil = &until
				}
			}
		}
		page.Passes = append(page.Passes, pass)
		previous = id
	}
	tip := page.Passes[len(page.Passes)-1]
	page.Through = tip.ID
	sim.Record.LatestCommittedInput = &verdictCommittedInput{Input: tip.Input, DecidedAt: tip.DecidedAt, PassID: tip.ID}
	sim.Record.DecisionPassPages = map[int][]verdictPassPage{1: {page}}
	return sim
}

func simulateVerdictTime(seed uint64, options verdictSimOptions) verdictSimulation {
	random := rand.New(rand.NewPCG(seed, 0x286b44f4d06dc6e5))
	switch seed % 64 {
	case 0:
		return verdictSimulateHiddenCloser(options)
	case 1:
		return verdictSimulateReversal(options)
	case 2:
		return verdictSimulateLateGapWrite(options)
	case 3:
		return verdictSimulateInsertSecond(options)
	case 4:
		return verdictSimulateGapDeadline(options)
	case 5:
		return verdictSimulatePendingCloser(options)
	case 6:
		return verdictSimulateGapAfterReadLimit(options)
	case 7:
		return verdictSimulateWorkerHandoff(options)
	}
	count := 1
	if options.allows(verdictSimTwoPulls) {
		count += random.IntN(2)
	}
	h := newVerdictSimHistory(options, count)
	start := 12*time.Hour + time.Duration(random.IntN(1000))*time.Millisecond
	if options.allows(verdictSimMidnight) && random.IntN(3) == 0 {
		start = verdictSimDay - time.Duration(random.IntN(16)+1)*time.Second
	}
	for pull := range h.pulls {
		h.rank(pull, start-time.Second)
	}
	if options.allows(verdictSimReadCutoff) && random.IntN(6) == 0 {
		start = 2*verdictSimDay - time.Duration(random.IntN(16)+1)*time.Second
	}
	pick := func(behavior verdictSimBehavior, denominator int) bool {
		return random.IntN(denominator) == 0 && options.allows(behavior)
	}
	webhookOffset := func() time.Duration {
		if pick(verdictSimSourceTimeOffset, 6) {
			return time.Duration(random.IntN(3)-2) * time.Second
		}
		return 0
	}
	stages := 3 + random.IntN(3)
	var plans [2]verdictSimPlan
	var finishes [5]time.Duration
	for round := range stages {
		readAt := start + 600*time.Millisecond
		var sampleLag, commitLag, sendLag, insertLag time.Duration
		if options.allows(verdictSimSnapshotLag) {
			sampleLag = time.Duration(100+random.IntN(800)) * time.Millisecond
		}
		if options.allows(verdictSimCommitLag) {
			commitLag = time.Duration(10+random.IntN(550)) * time.Millisecond
		}
		if options.allows(verdictSimSendLag) {
			sendLag = time.Duration(10+random.IntN(500)) * time.Millisecond
		}
		if options.allows(verdictSimInsertLag) {
			insertLag = time.Duration(20+random.IntN(1250)) * time.Millisecond
		}
		for pull := range h.pulls {
			if round > 0 && pick(verdictSimHeadChange, 7) {
				h.push(pull, start)
			}
			if round > 0 && !pick(verdictSimMissingDelivery, 5) {
				h.rank(pull, start)
			}
			label := "needs-review"
			if pick(verdictSimHumanHeld, 2) {
				label = verdictSimHeldLabel
			}
			if label == verdictSimHeldLabel || options.allows(verdictSimHumanOther) {
				at := start + time.Duration(100+random.IntN(1100))*time.Millisecond
				state := h.pulls[pull].other
				if label == verdictSimHeldLabel {
					state = h.pulls[pull].held
				}
				h.person(pull, at, label, !state, pick(verdictSimUnnamed, 5), time.Duration(random.IntN(600))*time.Millisecond,
					webhookOffset(), pick(verdictSimMissingDelivery, 10))
			}
			plan := verdictSimPlan{
				verdict:      []string{"free", "held", "held", "unread"}[random.IntN(4)],
				unreadLabels: pick(verdictSimUnreadLabels, 12),
				applyAfter:   time.Duration(40+random.IntN(550)) * time.Millisecond,
				sourceOffset: webhookOffset(),
				unnamed:      pick(verdictSimUnnamed, 9),
				loseInsert:   pick(verdictSimMissingInsert, 8),
			}
			plan.peer = plan.verdict == "unread" && pick(verdictSimPeerGap, 2)
			if pick(verdictSimAppReject, 7) {
				plan.reply = verdictSimReject
			} else if pick(verdictSimAppTimeout, 4) {
				switch random.IntN(3) {
				case 0:
					if options.allows(verdictSimTimeoutAppliesEarly) {
						plan.reply = verdictSimApplyBeforeTimeout
					}
				case 1:
					if options.allows(verdictSimTimeoutAppliesLate) {
						plan.reply = verdictSimApplyAfterTimeout
						plan.applyAfter += time.Duration(random.IntN(12)+2) * time.Second
					}
				case 2:
					if options.allows(verdictSimTimeoutNeverApplies) {
						plan.reply = verdictSimNeverApply
					}
				}
			}
			plans[pull] = plan
		}
		failed := pick(verdictSimFailedDecide, 6)
		finished := h.pass(readAt, sampleLag, commitLag, sendLag, insertLag, failed, plans[:count])
		finishes[round] = finished
		if !failed && pick(verdictSimLateFill, 3) {
			fillAt := finished + 500*time.Millisecond
			failedFill := pick(verdictSimFailedFill, 4)
			h.fill(fillAt, failedFill)
			finished = fillAt
			if failedFill {
				finished += 2 * time.Second
				h.fill(finished, false)
			}
		}
		start = max(start+2*time.Second, finished+200*time.Millisecond)
	}
	last := max(start+20*time.Minute, verdictSimLateRead)
	githubRead, dispatchRead := last, last+time.Second
	if pick(verdictSimReadDuringHistory, 3) {
		anchor := finishes[random.IntN(stages)]
		githubRead = anchor - time.Duration(random.IntN(500))*time.Millisecond
		dispatchRead = githubRead + time.Duration(random.IntN(2200))*time.Millisecond
	}
	return h.collect(githubRead, dispatchRead)
}

func verdictSimulateHiddenCloser(options verdictSimOptions) verdictSimulation {
	h := newVerdictSimHistory(options, 1)
	start := 12 * time.Hour
	h.rank(0, start)
	plan := verdictSimPlan{verdict: "held", applyAfter: 8 * time.Second}
	if options.allows(verdictSimAppTimeout) && options.allows(verdictSimTimeoutAppliesLate) {
		plan.reply = verdictSimApplyAfterTimeout
	}
	finished := h.pass(start+time.Second, 0, 0, 0, 0, false, []verdictSimPlan{plan})
	if options.allows(verdictSimHiddenCloser) && plan.reply == verdictSimApplyAfterTimeout {
		h.pass(finished+2*time.Second, 0, 0, 0, 0, false, []verdictSimPlan{{verdict: "free"}})
	}
	return h.collect(verdictSimLateRead, verdictSimLateRead+time.Second)
}

func verdictSimulateReversal(options verdictSimOptions) verdictSimulation {
	h := newVerdictSimHistory(options, 1)
	start := 12 * time.Hour
	h.rank(0, start)
	free := []verdictSimPlan{{verdict: "free"}}
	h.pass(start+time.Second, 0, 0, 0, 0, false, free)
	if options.allows(verdictSimHumanHeld) {
		h.person(0, start+2*time.Second, verdictSimHeldLabel, true, false, 0, 0, false)
		if options.allows(verdictSimHumanReversal) {
			h.person(0, start+3*time.Second, verdictSimHeldLabel, false, false, 0, 0, false)
		}
	}
	h.pass(start+4*time.Second, 0, 0, 0, 0, false, free)
	return h.collect(start+30*time.Second, start+31*time.Second)
}
func (h *verdictSimHistory) changeHeldLabel(at time.Duration, actor verdictSimActor, add bool) {
	if actor == verdictSimBot {
		verdict := "free"
		if add {
			verdict = "held"
		}
		const sendDelay = time.Millisecond
		h.pass(at-sendDelay, 0, 0, 0, 0, false, []verdictSimPlan{
			{verdict: verdict, applyAfter: sendDelay},
		})
		return
	}
	h.schedule(verdictSimMutation{at: at, actor: actor, label: verdictSimHeldLabel, add: add})
}

func verdictSimulateLabelChangeAndReversal(tamperAt, restoreAt, decideAt time.Duration, tamper, restore verdictSimActor, held bool) (verdictSimulation, verdictSimKey) {
	h := newVerdictSimHistory(verdictSimOptions{}, 1)
	want := "free"
	if held {
		want = "held"
	}
	plans := []verdictSimPlan{{verdict: want}}
	h.pass(tamperAt-10*time.Second, 0, 0, 0, 0, false, plans)
	h.changeHeldLabel(tamperAt, tamper, !held)
	h.changeHeldLabel(restoreAt, restore, held)
	eventAt := min(max(tamperAt, 0), verdictSimDay-time.Second)
	h.source(0, h.gitHub(eventAt), decideAt-time.Millisecond, "github", "ready_for_review", "review", 0)
	h.pass(decideAt, 0, 0, 0, 0, false, plans)
	return h.collect(verdictSimLateRead, verdictSimLateRead+time.Second), verdictSimKey{1, h.process(decideAt)}
}

func verdictSimulateLateGapWrite(options verdictSimOptions) verdictSimulation {
	h := newVerdictSimHistory(options, 1)
	start := -25 * time.Second
	if !options.allows(verdictSimMidnight) {
		start = 12 * time.Hour
	}
	h.rank(0, start)
	plan := verdictSimPlan{verdict: "held", applyAfter: 12 * time.Second}
	if options.allows(verdictSimAppTimeout) && options.allows(verdictSimTimeoutAppliesLate) {
		plan.reply = verdictSimApplyAfterTimeout
	}
	h.pass(start+time.Second, 0, 0, 0, 0, false, []verdictSimPlan{plan})
	h.rank(0, start+27*time.Second)
	gap := verdictSimPlan{verdict: "unread", peer: options.allows(verdictSimPeerGap)}
	h.pass(start+28*time.Second, 0, 0, 0, 0, false, []verdictSimPlan{gap})
	return h.collect(start+40*time.Second, start+41*time.Second)
}

func verdictSimulateInsertSecond(options verdictSimOptions) verdictSimulation {
	h := verdictSimInsertSecondHistory(options)
	return h.collect(verdictSimLateRead, verdictSimLateRead+time.Second)
}

func verdictSimInsertSecondHistory(options verdictSimOptions) verdictSimHistory {
	h := newVerdictSimHistory(options, 1)
	start := 18*time.Hour + 5*time.Second
	h.rank(0, start)
	firstLag, secondLag := 530*time.Millisecond, 280*time.Millisecond
	if !options.allows(verdictSimInsertSecondCollision) {
		firstLag = 430 * time.Millisecond
	}
	if !options.allows(verdictSimInsertLag) {
		firstLag, secondLag = 0, 0
	}
	held := []verdictSimPlan{{verdict: "held", applyAfter: 100 * time.Millisecond}}
	h.pass(start+400*time.Millisecond, 0, 0, 0, firstLag, false, held)
	if options.allows(verdictSimHumanHeld) {
		h.person(0, start+1100*time.Millisecond, verdictSimHeldLabel, false, false, 0, 0, false)
	}
	h.pass(start+1350*time.Millisecond, 0, 0, 0, 0, false, []verdictSimPlan{{verdict: "free"}})
	h.rank(0, start+1500*time.Millisecond)
	held[0].applyAfter = 200 * time.Millisecond
	h.pass(start+1600*time.Millisecond, 0, 0, 0, secondLag, false, held)
	return h
}

func verdictSimulateGapDeadline(options verdictSimOptions) verdictSimulation {
	h := newVerdictSimHistory(options, 1)
	start := verdictSimDay - 2*time.Minute
	if !options.allows(verdictSimMidnight) {
		start = 12 * time.Hour
	}
	if options.allows(verdictSimHumanHeld) {
		h.person(0, start-10*time.Second, verdictSimHeldLabel, true, false, 0, 0, false)
	}
	h.rank(0, start)
	plans := []verdictSimPlan{{verdict: "unread", peer: options.allows(verdictSimPeerGap), applyAfter: 160 * time.Millisecond}}
	h.pass(start+2*time.Second, 0, 0, 0, 0, false, plans)
	afterDeadline := start + 10*time.Second + verdictSimGap
	if options.allows(verdictSimRecordedWrites) {
		h.advance(afterDeadline)
		h.writeBatch(afterDeadline, 0, []bool{h.pulls[0].held}, h.decisions, plans)
	}
	return h.collect(afterDeadline+time.Second, afterDeadline+2*time.Second)
}

func verdictSimulatePendingCloser(options verdictSimOptions) verdictSimulation {
	h := newVerdictSimHistory(options, 1)
	start := 12 * time.Hour
	h.rank(0, start)
	plan := verdictSimPlan{verdict: "held", applyAfter: 8 * time.Second}
	if options.allows(verdictSimAppTimeout) && options.allows(verdictSimTimeoutAppliesLate) {
		plan.reply = verdictSimApplyAfterTimeout
	}
	finished := h.pass(start+time.Second, 0, 0, 0, 0, false, []verdictSimPlan{plan})
	h.rank(0, finished+time.Second)
	if options.allows(verdictSimHiddenCloser) {
		h.pass(finished+2*time.Second, 0, 12*time.Second, 0, 0, false, []verdictSimPlan{{verdict: "free"}})
	}
	return h.collect(start+32*time.Second, start+33*time.Second)
}

func verdictSimulateGapAfterReadLimit(options verdictSimOptions) verdictSimulation {
	h := newVerdictSimHistory(options, 1)
	limit := 2 * verdictSimDay
	h.rank(0, limit-26*time.Second)
	plan := verdictSimPlan{verdict: "held", applyAfter: 12 * time.Second}
	if options.allows(verdictSimAppTimeout) && options.allows(verdictSimTimeoutAppliesLate) {
		plan.reply = verdictSimApplyAfterTimeout
	}
	h.pass(limit-25*time.Second, 0, 0, 0, 0, false, []verdictSimPlan{plan})
	h.rank(0, limit-4*time.Second)
	h.rows[len(h.rows)-1].wire.EventAt = h.process(verdictSimDay - time.Minute)
	gap := verdictSimPlan{verdict: "unread", peer: options.allows(verdictSimPeerGap)}
	h.pass(limit-3*time.Second, 0, 0, 0, 0, false, []verdictSimPlan{gap})
	return h.collect(limit+20*time.Minute, limit+20*time.Minute+time.Second)
}

func TestVerdictTimeSimulatorPendingCloser(t *testing.T) {
	t.Parallel()
	withCloser := simulateVerdictTime(5, verdictSimOptions{})
	control := simulateVerdictTime(5, verdictSimOptions{Disable: verdictSimHiddenCloser})
	if !reflect.DeepEqual(withCloser.Record, control.Record) {
		t.Fatal("the uncommitted pass changed the collected evidence")
	}
	if !slices.ContainsFunc(withCloser.Record.Decisions, func(row journalRow) bool { return row.DecidedAt == nil }) {
		t.Fatal("the Dispatch read did not see the pending row")
	}
	for key, truth := range withCloser.Truth {
		if truth.Status != verdictSimMissed || control.Truth[key].Status != verdictSimMet {
			t.Fatalf("decision %v: got %v with and %v without the pending closer", key, truth, control.Truth[key])
		}
	}
	assertVerdictSimSound(t, 5, withCloser)
}

func verdictSimulateWorkerHandoff(options verdictSimOptions) verdictSimulation {
	options.GitHubOffset, options.ProcessOffset, options.DatabaseOffset = 0, 0, 0
	h := newVerdictSimHistory(options, 1)
	start := 16 * time.Hour
	h.person(0, start-2*time.Minute, verdictSimHeldLabel, true, false, 0, 0, true)
	h.rank(0, start-1100*time.Millisecond)
	if options.allows(verdictSimWorkerHandoff) {
		h.options.ProcessOffset = 2 * time.Second
	}
	h.pass(start-time.Second, 0, 0, 0, 0, false, []verdictSimPlan{{verdict: "held"}})
	h.rank(0, start-100*time.Millisecond)
	if options.allows(verdictSimWorkerHandoff) {
		h.options.ProcessOffset = -2 * time.Second
	}
	h.pass(start, 0, 0, 0, 0, false, []verdictSimPlan{{verdict: "free", applyAfter: 8 * time.Second}})
	return h.collect(verdictSimLateRead, verdictSimLateRead+time.Second)
}

func TestVerdictTimeSimulatorWorkerHandoff(t *testing.T) {
	t.Parallel()
	for _, behavior := range []verdictSimBehavior{0, verdictSimWorkerHandoff} {
		sim := simulateVerdictTime(7, verdictSimOptions{Disable: behavior})
		if len(sim.Truth) != 2 {
			t.Fatalf("the simulation recorded %d decisions, want two", len(sim.Truth))
		}
		for key, truth := range sim.Truth {
			if !truth.InDay || truth.Status != verdictSimMet {
				t.Fatalf("physical decision %v was not met: %+v", key, truth)
			}
		}
		assertVerdictSimSound(t, 7, sim)
	}
}

func TestVerdictTimeSimulatorHiddenCloser(t *testing.T) {
	t.Parallel()
	withCloser := simulateVerdictTime(0, verdictSimOptions{})
	control := simulateVerdictTime(0, verdictSimOptions{Disable: verdictSimHiddenCloser})
	if !reflect.DeepEqual(withCloser.Record, control.Record) {
		t.Fatal("the hidden pass changed collected evidence")
	}
	if len(withCloser.Truth) != 1 || len(control.Truth) != 1 {
		t.Fatalf("want one recorded decision in each history, got %v and %v", withCloser.Truth, control.Truth)
	}
	for key, outcome := range withCloser.Truth {
		if !outcome.InDay || outcome.Status != verdictSimMissed || control.Truth[key].Status != verdictSimMet {
			t.Fatalf("the hidden pass should cut off the repair of %v, got %+v and %+v without the hidden pass", key, outcome, control.Truth[key])
		}
	}
	assertVerdictSimSound(t, 0, withCloser)
}

func TestVerdictTimeSimulatorInsertSecond(t *testing.T) {
	t.Parallel()
	sim := simulateVerdictTime(3, verdictSimOptions{})
	control := simulateVerdictTime(3, verdictSimOptions{Disable: verdictSimInsertSecondCollision})
	writes := slices.Clone(sim.Record.LabelWrites)
	if len(writes) != 2 || len(control.Record.LabelWrites) != 2 || len(sim.Truth) != 3 {
		t.Fatalf("want two writes and three decisions, got %v and %v", writes, sim.Truth)
	}
	if moved := writes[0].WrittenAt.Sub(control.Record.LabelWrites[0].WrittenAt); moved != 100*time.Millisecond {
		t.Fatalf("the control should move the first insert 100ms, got %s", moved)
	}
	writes[0].WrittenAt = control.Record.LabelWrites[0].WrittenAt
	normalized := sim.Record
	normalized.LabelWrites = writes
	if !reflect.DeepEqual(normalized, control.Record) || !reflect.DeepEqual(sim.Truth, control.Truth) {
		t.Fatal("moving the first insert changed other evidence or true history")
	}
	for key, truth := range sim.Truth {
		if !truth.InDay || truth.Status != verdictSimMet {
			t.Fatalf("all three decisions are met, got %v for %v", truth, key)
		}
	}
	assertVerdictSimSound(t, 3, control)
	assertVerdictSimSound(t, 3, sim)
}

func assertVerdictSimSound(t *testing.T, seed uint64, sim verdictSimulation) {
	t.Helper()
	r := &sim.Record
	day, err := time.Parse(time.DateOnly, r.Day)
	if err != nil {
		t.Fatal(err)
	}
	pulls := make(map[int]*dayPull, len(r.PullRequests))
	pushes := make(map[int][]repoActivity, len(r.PullRequests))
	for i := range r.PullRequests {
		p := &r.PullRequests[i]
		pulls[p.Number] = p
		pushes[p.Number] = p.pushes(r.activityOf(*p))
	}
	var out result
	r.checkLabelWrites(day, day.AddDate(0, 0, 1), pulls, pushes, &out)
	allMet, anyMissed, judged := true, false, 0
	for _, truth := range sim.Truth {
		if truth.InDay {
			judged++
			allMet = allMet && truth.Status == verdictSimMet
			anyMissed = anyMissed || truth.Status == verdictSimMissed
		}
	}
	if judged == 0 {
		return
	}
	if (len(out.failures) > 0 && !anyMissed) || (len(out.failures) == 0 && len(out.unknown) == 0 && !allMet) {
		evidence, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		t.Fatalf("seed %d disagrees with true decisions %v: failures %v, unknown %v\n%s", seed, sim.Truth, out.failures, out.unknown, evidence)
	}
}

func TestVerdictTimeSimulatorOutcomes(t *testing.T) {
	t.Parallel()
	options := verdictSimOptions{GitHubOffset: 40 * time.Millisecond, ProcessOffset: -30 * time.Millisecond, DatabaseOffset: 50 * time.Millisecond}
	randomCase := simulateVerdictTime(11, options)
	if len(randomCase.Record.Decisions) == 0 || len(randomCase.Record.PullRequests) == 0 ||
		!reflect.DeepEqual(randomCase, simulateVerdictTime(11, options)) {
		t.Fatal("the randomized history with independent clocks did not reproduce a populated record")
	}
	for _, tc := range []struct {
		seed    uint64
		disable verdictSimBehavior
		reason  string
	}{{1, verdictSimHumanReversal, "S1"}, {2, verdictSimTimeoutAppliesLate, "S2"}} {
		sim := simulateVerdictTime(tc.seed, verdictSimOptions{})
		if !reflect.DeepEqual(sim, simulateVerdictTime(tc.seed, verdictSimOptions{})) {
			t.Fatalf("seed %d did not reproduce its evidence and true outcomes", tc.seed)
		}
		matching := func(out verdictSimOutcome) bool {
			return out.InDay && out.Status == verdictSimUnknown && out.Reason == tc.reason
		}
		found := false
		for _, out := range sim.Truth {
			found = found || matching(out)
		}
		if !found {
			t.Fatalf("seed %d did not exercise %s: %v", tc.seed, tc.reason, sim.Truth)
		}
		control := simulateVerdictTime(tc.seed, verdictSimOptions{Disable: tc.disable})
		for _, out := range control.Truth {
			if matching(out) {
				t.Fatalf("seed %d still exercised %s with its cause disabled", tc.seed, tc.reason)
			}
		}
	}
}

func BenchmarkVerdictTimeSimulator(b *testing.B) {
	for seed := 0; b.Loop(); seed++ {
		simulateVerdictTime(uint64(seed), verdictSimOptions{})
	}
}
