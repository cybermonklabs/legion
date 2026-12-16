package bussig

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Lane is a bus lane one producer alone writes.
type Lane struct {
	// Name is the lane's name in metrics, logs and the listener's trust answer.
	Name string
	// Prefix begins every subject of the lane.
	Prefix string
	// Source is the envelope source that names the lane's producer: a message on an agent subject
	// under it is judged on the lane. Empty for a lane whose messages are no envelopes.
	Source string
	// Purpose is what the producer signs the lane's messages for.
	Purpose Purpose
	// KeysName and SignedFromName are the lane's files in a trust directory: its key ids and its
	// cutover instant. A lane with no SignedFromName is in force from its first message.
	KeysName, SignedFromName string
}

var (
	// GitHubEnvelopes is the webhook listener's lane.
	GitHubEnvelopes = Lane{
		Name: "github", Prefix: contracts.GithubTopicPrefix, Source: "github", Purpose: GitHubEnvelope,
		KeysName: "GITHUB_ENVELOPE_KEYS", SignedFromName: "GITHUB_ENVELOPE_SIGNED_FROM",
	}
	// DispatchEvents is Dispatch's lane.
	DispatchEvents = Lane{
		Name: "dispatch", Prefix: "notifications.dispatch.", Source: "dispatch", Purpose: DispatchEvent,
		KeysName: "DISPATCH_EVENT_KEYS", SignedFromName: "DISPATCH_EVENT_SIGNED_FROM",
	}
)

var lanes = []Lane{GitHubEnvelopes, DispatchEvents}

// Lanes are a copy, in a fixed order that snapshots and the trust revision follow.
func Lanes() []Lane { return slices.Clone(lanes) }

// LanesOf are the lanes a message stored on subject with payload data is judged on: the lane whose
// prefix begins subject, or, on an agent subject, each lane whose source the envelope names. Every
// top-level member whose key is "source" in any case counts, a repeated one too: Go's decoder
// keeps a string over a later null of the same key and matches keys in any case, and a JavaScript
// reader takes the last, so no reader can take as a producer's word a message judged on no lane.
// An envelope that names both producers is judged on both. Member values are skipped at any depth,
// as the TypeScript reader parses them, and an object that cannot be read to its end, which no
// reader can then trust to name no producer, is judged on both.
func LanesOf(subject string, data []byte) []Lane {
	for _, lane := range lanes {
		if strings.HasPrefix(subject, lane.Prefix) {
			return []Lane{lane}
		}
	}
	if !strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return nil
	}
	named, finished := envelopeSources(data)
	var on []Lane
	for _, lane := range lanes {
		if lane.Source != "" && (named[lane.Source] || !finished) {
			on = append(on, lane)
		}
	}
	return on
}

// byteOrderMark is the UTF-8 byte order mark, which a JavaScript reader's TextDecoder drops before
// it parses a payload, so a payload that begins with it is read as the object after it.
var byteOrderMark = []byte("\ufeff")

// envelopeSources are the string values, trimmed of white space, of each top-level member of data
// whose key is "source" in any case, and whether the object was read to its end. A payload that
// is no object names no source.
func envelopeSources(data []byte) (map[string]bool, bool) {
	named := map[string]bool{}
	s := scanner{data: bytes.TrimPrefix(data, byteOrderMark)}
	s.space()
	if !s.eat('{') {
		return named, true
	}
	if s.space(); s.eat('}') {
		return named, true
	}
	for {
		s.space()
		key, ok := s.str()
		if s.space(); !ok || !s.eat(':') {
			return named, false
		}
		s.space()
		start := s.i
		if !s.value() {
			return named, false
		}
		var source string
		if strings.EqualFold(key, "source") && json.Unmarshal(s.data[start:s.i], &source) == nil {
			named[strings.TrimSpace(source)] = true
		}
		s.space()
		if s.eat('}') {
			return named, true
		}
		if !s.eat(',') {
			return named, false
		}
	}
}

// scanner walks JSON text without decoding nested values, so their depth is not bounded as Go's
// decoder bounds it.
type scanner struct {
	data []byte
	i    int
}

func (s *scanner) space() {
	for s.i < len(s.data) && strings.IndexByte(" \t\n\r", s.data[s.i]) >= 0 {
		s.i++
	}
}

func (s *scanner) eat(c byte) bool {
	if s.i < len(s.data) && s.data[s.i] == c {
		s.i++
		return true
	}
	return false
}

func (s *scanner) str() (string, bool) {
	start := s.i
	var value string
	ok := s.skipString() && json.Unmarshal(s.data[start:s.i], &value) == nil
	return value, ok
}

func (s *scanner) skipString() bool {
	if !s.eat('"') {
		return false
	}
	for s.i < len(s.data) {
		switch s.data[s.i] {
		case '\\':
			s.i += 2
		case '"':
			s.i++
			return true
		default:
			s.i++
		}
	}
	return false
}

// value skips one value: a string, an object or array of any depth, or a literal.
func (s *scanner) value() bool {
	depth := 0
	for s.i < len(s.data) {
		switch c := s.data[s.i]; {
		case c == '"':
			if !s.skipString() {
				return false
			}
		case c == '{' || c == '[':
			depth++
			s.i++
		case c == '}' || c == ']':
			if depth == 0 {
				return false
			}
			depth--
			s.i++
		case depth == 0:
			start := s.i
			for s.i < len(s.data) && strings.IndexByte(",}] \t\n\r", s.data[s.i]) < 0 {
				s.i++
			}
			return s.i > start
		default:
			s.i++
		}
		if depth == 0 {
			return true
		}
	}
	return false
}
