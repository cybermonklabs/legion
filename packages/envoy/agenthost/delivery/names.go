package delivery

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

type named struct {
	ID    string   `json:"id"`
	Names []string `json:"names"`
}

type names struct {
	known map[string]string
	keep  func(named, time.Time)
}

func newNames(keep func(named, time.Time)) *names {
	return &names{known: map[string]string{}, keep: keep}
}

func (n *names) restore(one named, at, now time.Time) bool {
	if now.Sub(at) > NamesKept {
		return false
	}
	for _, name := range one.Names {
		n.known[name] = one.ID
	}
	return true
}

func (n *names) id(e listenerwire.Envelope, own string, now time.Time) string {
	mine, id := namesOf(e), own
	for _, name := range mine {
		if known := n.known[name]; known != "" {
			id = known
			break
		}
	}
	mine = slices.DeleteFunc(mine, func(name string) bool { return n.known[name] != "" })
	if len(mine) == 0 {
		return id
	}
	for _, name := range mine {
		n.known[name] = id
	}
	if n.keep != nil {
		n.keep(named{ID: id, Names: mine}, now)
	}
	return id
}

func namesOf(e listenerwire.Envelope) []string {
	of := []string{e.Source}
	if e.Source == "agent" || e.Source == "envoy" {
		of = []string{"session", e.SourceSession, firstOf(e.Payload, e.PayloadSummary)}
	}
	var all []string
	add := func(rule, value string) {
		text, _ := json.Marshal(append([]string{rule, value}, of...))
		sum := sha256.Sum256(text)
		all = append(all, hex.EncodeToString(sum[:16]))
	}
	if e.EventID != "" {
		add("event", e.EventID)
	}
	if e.DedupeKey != "" && contracts.DedupeKeyNamesTheUpstreamEvent(e) {
		add("key", e.DedupeKey)
	}
	return all
}
