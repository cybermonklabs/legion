package catchup

import "time"

// KeySightingOutcome is what a confirming read of a missing-key sighting did, or its drop
// (keyOutcome).
type KeySightingOutcome = keyOutcome

// The outcomes of a confirming read of a missing-key sighting, and its drop.
const (
	KeySightingReadFailed = keyReadFailed
	KeySightingCleared    = keyCleared
	KeySightingCounted    = keyCounted
	KeySightingKept       = keyKept
	KeySightingReplaced   = keyReplaced
	KeySightingDropped    = keyDropped
)

// SetKeySightingReads tells f, with the session, of what each confirming read of cfg's missing-key
// sightings did, and of each drop, once the replica's sightings and series show it. SetHooks sets
// every point anew, so call it after SetHooks.
func SetKeySightingReads(cfg *Config, f func(sid string, outcome KeySightingOutcome, at time.Time)) {
	cfg.hooks.keySightingRead = f
}

// KeySightingTimesForTest is s's time after a sighting at which its confirming read comes, and the
// time after which an uncounted sighting is dropped and a held counted one read again.
func KeySightingTimesForTest(s *Service) (window, drop time.Duration) {
	return s.keyWindow, s.keyDrop
}
