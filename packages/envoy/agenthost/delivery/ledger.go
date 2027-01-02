package delivery

import (
	"sort"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

type identity struct {
	EventID   string `json:"event_id,omitempty"`
	DedupeKey string `json:"dedupe_key,omitempty"`
}

func (i identity) empty() bool { return i.EventID == "" && i.DedupeKey == "" }

func identityOf(e listenerwire.Envelope) identity {
	id := identity{EventID: e.EventID}
	if e.DedupeKey != "" && contracts.DedupeKeyNamesTheUpstreamEvent(e) {
		id.DedupeKey = e.DedupeKey
	}
	return id
}

type entry struct {
	identity
	At int64 `json:"at"`
}

type ledger struct {
	kept    time.Duration
	limit   int
	entries []*entry
	byEvent map[string]*entry
	byKey   map[string]*entry
}

func newLedger(kept time.Duration, limit int) *ledger {
	return &ledger{kept: kept, limit: limit, byEvent: map[string]*entry{}, byKey: map[string]*entry{}}
}

func (l *ledger) drop() {
	oldest := l.entries[0]
	l.entries[0] = nil
	l.entries = l.entries[1:]
	if oldest.EventID != "" && l.byEvent[oldest.EventID] == oldest {
		delete(l.byEvent, oldest.EventID)
	}
	if oldest.DedupeKey != "" && l.byKey[oldest.DedupeKey] == oldest {
		delete(l.byKey, oldest.DedupeKey)
	}
}

func (l *ledger) add(e *entry) {
	if l.limit <= 0 {
		return
	}
	for len(l.entries) >= l.limit {
		l.drop()
	}
	l.entries = append(l.entries, e)
	if e.EventID != "" {
		l.byEvent[e.EventID] = e
	}
	if e.DedupeKey != "" {
		l.byKey[e.DedupeKey] = e
	}
}

func (l *ledger) expire(now time.Time) {
	at := now.UnixMilli()
	for len(l.entries) > 0 && time.Duration(at-l.entries[0].At)*time.Millisecond >= l.kept {
		l.drop()
	}
}

func (l *ledger) has(id identity, now time.Time) bool {
	l.expire(now)
	if id.EventID != "" && l.byEvent[id.EventID] != nil {
		return true
	}
	return id.DedupeKey != "" && l.byKey[id.DedupeKey] != nil
}

func (l *ledger) record(id identity, now time.Time) *entry {
	if id.empty() || l.has(id, now) {
		return nil
	}
	e := &entry{identity: id, At: now.UnixMilli()}
	l.add(e)
	return e
}

func (l *ledger) restore(restored []entry, now time.Time) {
	l.entries, l.byEvent, l.byKey = nil, map[string]*entry{}, map[string]*entry{}
	kept := make([]entry, 0, len(restored))
	for _, e := range restored {
		if !e.empty() && time.Duration(now.UnixMilli()-e.At)*time.Millisecond < l.kept {
			kept = append(kept, e)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].At < kept[j].At })
	for _, e := range kept {
		l.add(&e)
	}
}

func (l *ledger) size() int { return len(l.entries) }
