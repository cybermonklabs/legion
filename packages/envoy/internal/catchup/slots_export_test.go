package catchup

import "time"

// The rate slots' constants (slots.go), for the tests that run them.
const (
	RateSlotCount = rateSlotCount
	SlotRenewal   = slotRenewal
	SlotCutoff    = slotCutoff
	SlotTakeWait  = slotTakeWait
	SlotDrift     = slotDrift
	SlotPingEvery = slotPingEvery
)

// SlotFault is what a test makes of one write of a rate slot (slotFault).
type SlotFault = slotFault

// The faults of a slot's write: sent, sent with its answer lost, or lost unsent.
const (
	SlotSent       = slotSent
	SlotAnswerLost = slotAnswerLost
	SlotUnsent     = slotUnsent
)

// SlotHooks are the points a test of the rate slots holds or watches a replica's slots at (hooks),
// each nil for none.
type SlotHooks struct {
	// Clock is the monotonic clock the replica's slots run on, such as a catchuptest.RateClock.
	Clock interface {
		Now() time.Duration
		After(d time.Duration) <-chan struct{}
	}
	// Create is asked before each create of a never-written slot: true sends it as one PutKey with
	// no expectation.
	Create func(slot int) (dropExpectation bool)
	// Writing is asked before each write of a slot, with its kind (create, take or renewal).
	Writing func(slot int, kind string) SlotFault
	// Written is told what each write came to: acknowledged, refused or lost.
	Written func(slot int, kind, outcome string)
	// Reading answers each leader read of a slot in a take round in place of what it found: the
	// revision, 0 for a slot never written, the instance its value names, and whether the read
	// was answered.
	Reading func(slot int, revision uint64, holder string, ok bool) (uint64, string, bool)
	// PingAnswers takes the place of the instance ids a ping collected.
	PingAnswers func(ids []string) []string
	// Target takes the place of the share of the replica of rank among n where it answers true.
	Target func(n, rank int) (int, bool)
	// Subscribing is asked before each stored-read subscription the replica adds, with the subject
	// and how many it holds to it; an error refuses that addition.
	Subscribing func(subject string, held int) error
}

// SetSlotHooks gives cfg the slot hooks h, after SetHooks, which sets every other hook.
func SetSlotHooks(cfg *Config, h SlotHooks) {
	if h.Clock != nil {
		cfg.hooks.slotClock = h.Clock
	}
	cfg.hooks.rateSlotCreate = h.Create
	if h.Writing != nil {
		cfg.hooks.rateSlotWriting = func(slot int, kind slotWriteKind) slotFault { return h.Writing(slot, string(kind)) }
	}
	if h.Written != nil {
		cfg.hooks.rateSlotWritten = func(slot int, kind slotWriteKind, outcome slotOutcome) {
			h.Written(slot, string(kind), string(outcome))
		}
	}
	if h.Reading != nil {
		cfg.hooks.rateSlotReading = func(slot int, read slotRead) slotRead {
			read.revision, read.holder, read.ok = h.Reading(slot, read.revision, read.holder, read.ok)
			return read
		}
	}
	cfg.hooks.pingAnswers = h.PingAnswers
	cfg.hooks.slotTarget = h.Target
	cfg.hooks.storedReadSubscribing = h.Subscribing
}

// SlotTargetForTest is the share of the slots s's last ping gave it, 0 before its first.
func SlotTargetForTest(s *Service) int {
	s.slots.mu.Lock()
	defer s.slots.mu.Unlock()
	return s.slots.target
}

// SlotInstanceForTest is the instance id s's slot values name while it serves, "" while it does not.
func SlotInstanceForTest(s *Service) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.service == nil {
		return ""
	}
	return s.service.ID()
}

// ParseRateSlotKey answers the slot a key of envoy_context_records names (parseRateSlotKey).
func ParseRateSlotKey(key string) (int, bool) { return parseRateSlotKey(key) }
