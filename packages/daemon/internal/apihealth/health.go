package apihealth

import (
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/daemonwait"
)

type Identity struct {
	Claim       claim.Token
	Session     string
	Generation  uint64
	Incarnation string
	PodUID      string
}

type State uint8

const (
	Healthy State = iota
	Pending
	Open
)

type Witness uint8

const (
	ReporterWitness Witness = 1 << iota
	ProbeWitness
)

type Episode struct {
	Sequence     uint64
	Start        time.Time
	End          time.Time
	Witness      Witness
	ReporterPods int
}

type Snapshot struct {
	At           time.Time
	State        State
	RecheckAt    time.Time
	Episode      Episode
	Started      Episode
	Ended        Episode
	ReporterPods int
}

type Window struct {
	Claim    claim.Token
	Sequence uint64
}

type interval struct {
	start time.Time
	end   time.Time
}

type reporter struct {
	identity Identity
	contact  time.Time
}

type Health struct {
	mu             sync.Mutex
	at             time.Time
	lastContact    time.Time
	probeGood      time.Time
	probeQualified bool
	probeFailures  int
	mayOpen        bool
	reporters      map[claim.Token]reporter
	pods           map[string]int
	cohort         map[Identity]struct{}
	cohortPods     map[string]int
	episode        Episode
	sequence       uint64
	intervals      []interval
	windows        map[Window]time.Time
}

func New(boot time.Time) *Health {
	return &Health{
		at:          boot,
		lastContact: boot,
		mayOpen:     true,
		reporters:   make(map[claim.Token]reporter),
		pods:        make(map[string]int),
		windows:     make(map[Window]time.Time),
	}
}

func (h *Health) Contact(now time.Time, id Identity, reporterEligible bool) Snapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	result := h.begin(now)
	h.closeEpisode(&result)
	h.lastContact = h.at
	h.probeFailures = 0
	h.mayOpen = true
	if previous, exists := h.reporters[id.Claim]; exists {
		if reporterEligible && id.PodUID != "" && previous.identity == id {
			previous.contact = h.at
			h.reporters[id.Claim] = previous
			return h.snapshot(result)
		}
		h.dropReporter(previous.identity)
	}
	if reporterEligible && id.PodUID != "" {
		h.reporters[id.Claim] = reporter{identity: id, contact: h.at}
		h.pods[id.PodUID]++
	}
	return h.snapshot(result)
}

func (h *Health) Probe(now time.Time, success bool) Snapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	result := h.begin(now)
	if success {
		h.probeQualified = true
		h.probeGood = h.at
		h.probeFailures = 0
		if h.episode.Sequence != 0 && h.episode.Witness&ReporterWitness == 0 {
			h.closeEpisode(&result)
		}
		if h.episode.Sequence == 0 {
			h.mayOpen = true
		}
	} else if h.probeQualified && h.probeFailures < 3 {
		h.probeFailures++
	}
	h.reconcile(&result)
	return h.snapshot(result)
}

func (h *Health) Remove(now time.Time, id Identity) Snapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	result := h.begin(now)
	if current, exists := h.reporters[id.Claim]; exists && current.identity == id {
		h.dropReporter(id)
	}
	if _, exists := h.cohort[id]; exists {
		delete(h.cohort, id)
		decrementPod(h.cohortPods, id.PodUID)
	}
	h.reconcile(&result)
	return h.snapshot(result)
}

func (h *Health) Reconcile(now time.Time) Snapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.snapshot(h.begin(now))
}

func (h *Health) Overlap(since, until time.Time) (time.Duration, Snapshot) {
	h.mu.Lock()
	defer h.mu.Unlock()
	result := h.begin(until)
	var total time.Duration
	if until.After(since) {
		for _, closed := range h.intervals {
			end := closed.end
			if h.episode.Sequence != 0 && end.After(h.episode.Start) {
				end = h.episode.Start
			}
			total += clipped(closed.start, end, since, until)
		}
		if h.episode.Sequence != 0 {
			total += clipped(h.episode.Start, until, since, until)
		}
	}
	return total, h.snapshot(result)
}

func (h *Health) Retain(window Window, since time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.windows[window] = since
}

func (h *Health) Release(window Window) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.windows, window)
}

func (h *Health) Prune(now time.Time) Snapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	result := h.begin(now)
	oldest := h.at
	for _, since := range h.windows {
		if since.Before(oldest) {
			oldest = since
		}
	}
	count := 0
	for count < len(h.intervals) && !h.intervals[count].end.After(oldest) {
		count++
	}
	if count > 0 {
		remaining := copy(h.intervals, h.intervals[count:])
		clear(h.intervals[remaining:])
		h.intervals = h.intervals[:remaining]
		if remaining == 0 {
			h.intervals = nil
		}
	}
	return h.snapshot(result)
}

func (h *Health) begin(now time.Time) Snapshot {
	if now.After(h.at) {
		h.at = now
	}
	var result Snapshot
	h.reconcile(&result)
	return result
}

func (h *Health) reporterMissing() bool {
	if len(h.pods) < 2 {
		return false
	}
	for _, current := range h.reporters {
		if h.at.Before(current.contact.Add(daemonwait.ContactPeriod + daemonwait.ContactTimeout)) {
			return false
		}
	}
	return true
}

func (h *Health) probeFailed() bool {
	return h.probeQualified && h.probeFailures >= 3 && !h.at.Before(h.lastContact.Add(daemonwait.ContactSilence))
}

func (h *Health) reconcile(result *Snapshot) {
	probe := h.probeFailed()
	if h.episode.Sequence != 0 {
		previousWitness := h.episode.Witness
		if h.episode.Witness&ReporterWitness != 0 && len(h.cohortPods) < 2 {
			h.episode.Witness &^= ReporterWitness
		}
		h.episode.Witness &^= ProbeWitness
		if probe {
			h.episode.Witness |= ProbeWitness
		}
		h.episode.ReporterPods = len(h.cohortPods)
		if h.episode.Witness == 0 {
			h.episode.Witness = previousWitness
			h.closeEpisode(result)
		}
		return
	}
	if !h.mayOpen {
		return
	}
	reporters := h.reporterMissing() && !h.at.Before(h.lastContact.Add(daemonwait.ContactSilence))
	if !reporters && !probe {
		return
	}
	h.sequence++
	h.episode = Episode{Sequence: h.sequence, Start: h.lastContact}
	if reporters {
		h.episode.Witness |= ReporterWitness
		h.cohort = make(map[Identity]struct{}, len(h.reporters))
		h.cohortPods = make(map[string]int, len(h.pods))
		for _, current := range h.reporters {
			h.cohort[current.identity] = struct{}{}
			h.cohortPods[current.identity.PodUID]++
		}
		h.episode.ReporterPods = len(h.cohortPods)
	} else {
		h.episode.Start = h.probeGood
	}
	if probe {
		h.episode.Witness |= ProbeWitness
	}
	h.mayOpen = false
	result.Started = h.episode
}

func (h *Health) closeEpisode(result *Snapshot) {
	if h.episode.Sequence == 0 {
		return
	}
	h.episode.End = h.at
	result.Ended = h.episode
	if h.episode.End.After(h.episode.Start) {
		closed := interval{start: h.episode.Start, end: h.episode.End}
		count := len(h.intervals)
		for count > 0 && !closed.start.After(h.intervals[count-1].end) {
			count--
			if h.intervals[count].start.Before(closed.start) {
				closed.start = h.intervals[count].start
			}
		}
		h.intervals = append(h.intervals[:count], closed)
	}
	h.episode = Episode{}
	h.cohort = nil
	h.cohortPods = nil
}

func (h *Health) snapshot(result Snapshot) Snapshot {
	result.At = h.at
	result.ReporterPods = len(h.pods)
	if h.episode.Sequence != 0 {
		result.State = Open
		result.Episode = h.episode
		return result
	}
	if !h.mayOpen || h.at.Before(h.lastContact.Add(daemonwait.ContactPeriod+daemonwait.ContactTimeout)) {
		return result
	}
	if h.reporterMissing() {
		recheck := h.lastContact.Add(daemonwait.ContactSilence)
		if h.at.Before(recheck) {
			result.State = Pending
			result.RecheckAt = recheck
		}
	}
	if h.probeQualified && h.probeFailures > 0 {
		recheck := h.probeGood.Add(daemonwait.ContactSilence + daemonwait.ContactTimeout)
		if h.at.Before(recheck) && (result.RecheckAt.IsZero() || recheck.Before(result.RecheckAt)) {
			result.State = Pending
			result.RecheckAt = recheck
		}
	}
	return result
}

func (h *Health) dropReporter(id Identity) {
	delete(h.reporters, id.Claim)
	decrementPod(h.pods, id.PodUID)
}

func decrementPod(pods map[string]int, uid string) {
	if pods[uid] <= 1 {
		delete(pods, uid)
	} else {
		pods[uid]--
	}
}

func clipped(start, end, since, until time.Time) time.Duration {
	if start.Before(since) {
		start = since
	}
	if end.After(until) {
		end = until
	}
	if !end.After(start) {
		return 0
	}
	return end.Sub(start)
}
