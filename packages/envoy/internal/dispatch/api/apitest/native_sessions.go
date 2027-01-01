//go:build testhooks

package apitest

import (
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

// ReadServiceAway is the record of a read service that stopped two minutes ago, and ReadServiceBack that
// of one that has just been back for long enough, so that an absence can be known.
func ReadServiceAway() presence.ServiceRecord {
	now := time.Now()
	return presence.ServiceRecord{Since: now.Add(-time.Hour), StoredAt: now.Add(-2 * time.Minute), Revision: 1}
}

func ReadServiceBack() presence.ServiceRecord {
	now := time.Now()
	return presence.ServiceRecord{Since: now.Add(-contracts.SessionLiveWindow), StoredAt: now, Revision: 2}
}

// NativeSessions is an Envoy whose sessions are all on its native path: no listener knows one, and its
// presence alone tells of it.
type NativeSessions struct {
	mu      sync.Mutex
	stored  map[string]time.Time
	service presence.ServiceRecord
}

// Stand sets the read service's record, and when the presence of each session was last stored.
func (n *NativeSessions) Stand(service presence.ServiceRecord, stored map[string]time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.service, n.stored = service, maps.Clone(stored)
}

func (n *NativeSessions) Sessions() *EnvoySessions {
	return &EnvoySessions{
		Recorded: func(sessionID string) []presence.PresenceEntry {
			n.mu.Lock()
			defer n.mu.Unlock()
			return n.entries(sessionID)
		},
		EveryRecorded: func() []presence.SessionPresence {
			n.mu.Lock()
			defer n.mu.Unlock()
			var every []presence.SessionPresence
			for id := range n.stored {
				every = append(every, presence.SessionPresence{SessionID: id, Entries: n.entries(id)})
			}
			return every
		},
		Served: func() (presence.ServiceRecord, error) {
			n.mu.Lock()
			defer n.mu.Unlock()
			return n.service, nil
		},
	}
}

func (n *NativeSessions) entries(sessionID string) []presence.PresenceEntry {
	at, held := n.stored[sessionID]
	if !held {
		return nil
	}
	return []presence.PresenceEntry{{StoredAt: at, Record: &native.Presence{SessionID: sessionID, Title: "worker " + sessionID}}}
}
