package cievidence

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// revisionKind is the kind every revision's text names, so a value of another kind, a JetStream
// API answer among them, is never read as one.
const revisionKind = "ci-revision"

// Revision is one revision of a head's record, published on the head's subject (HeadSubject). It
// carries the head's whole record at one committed version, held runs left out, and the inclusive
// range of record changes it carries: from LowestSeq, the first change it carries, to Seq, the
// last, the sequence of the version it carries. Changes it carries after the first are changes
// joined into it. The sequence only grows for a head, so a consumer drops a revision it holds a
// newer one of (RevisionNewer).
type Revision struct {
	Seq       uint64 `json:"seq"`
	LowestSeq uint64 `json:"lowest_seq"`
	// Settled says every check of the record has finished and its settlement is ready.
	Settled bool `json:"settled"`
	// Complete says a whole read of GitHub made the record, and no run is held.
	Complete bool `json:"complete"`
	// AnswersRead says a version it carries was written by the answer to a read request.
	AnswersRead bool   `json:"answers_read"`
	Record      Record `json:"record"`
}

// revisionText is a revision's text: its kind, then the revision.
type revisionText struct {
	Kind string `json:"kind"`
	Revision
}

// Head is the head r is a revision of.
func (r Revision) Head() Head { return r.Record.Head }

// Covers reports whether r carries the change of head's record whose sequence is seq: r is of
// head, of the same repository and SHA, and seq lies in r's inclusive range, from LowestSeq to Seq.
// A read answer or a settlement names the change it made by its sequence, and matches the
// revision that covers it, whether that change was the revision's first or one joined into it.
func (r Revision) Covers(head Head, seq uint64) bool {
	return r.Head() == head && r.LowestSeq <= seq && seq <= r.Seq
}

// problem names what keeps r from being a revision, "" for none.
func (r Revision) problem() string {
	switch {
	case r.Seq == 0:
		return "its sequence is 0"
	case r.LowestSeq == 0 || r.LowestSeq > r.Seq:
		return fmt.Sprintf("its covered range %d to %d is no range of record changes", r.LowestSeq, r.Seq)
	}
	return r.Record.problem()
}

// EncodeRevision is r's text, or why r is no revision a reader would take.
func EncodeRevision(r Revision) ([]byte, error) {
	if reason := r.problem(); reason != "" {
		return nil, fmt.Errorf("cievidence: the revision %d of %s: %s", r.Seq, r.Head(), reason)
	}
	return json.Marshal(revisionText{Kind: revisionKind, Revision: r})
}

// NotARevisionError is DecodeRevision's refusal of a message on Subject: it is no revision of the
// head that Subject names, for Reason. A reader takes it and applies nothing of the message.
type NotARevisionError struct {
	Subject string
	Reason  string
}

func (e *NotARevisionError) Error() string {
	return fmt.Sprintf("cievidence: the message on %s is no revision of its head: %s", e.Subject, e.Reason)
}

// DecodeRevision reads data, a message on subject, as a revision of the head subject names. It
// decodes strictly and fails closed, with a *NotARevisionError: a text that is not one JSON object,
// that holds a member the contract does not know, that names another kind, that breaks a rule of
// the contract (a held run, a range of no changes, a head GitHub cannot name, an output above its
// bound), that is not the text EncodeRevision writes of the revision it holds (a member missing,
// at any depth, or written otherwise), or whose head's subject is not subject. Any caller can have
// the server store a JetStream API answer on a subject of the stream, as the reply of its request,
// so such an answer is refused like any other text that is no revision.
func DecodeRevision(subject string, data []byte) (Revision, error) {
	// The text EncodeRevision writes, as a reader most often takes it: decoded once, it passes
	// every rule, and written again it is data byte for byte, so the full reading below would take
	// it too. Any other text, and every text refused, takes the full reading, which names why.
	if text, err := decodeRevisionText(data); err == nil && text.Kind == revisionKind &&
		text.Revision.problem() == "" && HeadSubject(text.Head()) == subject {
		if canonical, err := json.Marshal(text); err == nil && bytes.Equal(canonical, data) {
			return text.Revision, nil
		}
	}
	refuse := func(format string, args ...any) (Revision, error) {
		return Revision{}, &NotARevisionError{Subject: subject, Reason: fmt.Sprintf(format, args...)}
	}
	var given any
	if err := json.Unmarshal(data, &given); err != nil {
		return refuse("it is not one JSON value: %v", err)
	}
	if _, ok := given.(map[string]any); !ok {
		return refuse("it is not a JSON object")
	}
	text, err := decodeRevisionText(data)
	if err != nil {
		return refuse("%v", err)
	}
	if text.Kind != revisionKind {
		return refuse("its kind is %q, not %q", text.Kind, revisionKind)
	}
	if reason := text.Revision.problem(); reason != "" {
		return refuse("%s", reason)
	}
	canonical, err := json.Marshal(text)
	if err != nil {
		return refuse("%v", err)
	}
	var want any
	if err := json.Unmarshal(canonical, &want); err != nil {
		return refuse("%v", err)
	}
	if member := firstDifference("", given, want); member != "" {
		return refuse("its member %s is not as the contract writes it", member)
	}
	if own := HeadSubject(text.Head()); own != subject {
		return refuse("it is a revision of %s, whose subject is %s", text.Head(), own)
	}
	return text.Revision, nil
}

// decodeRevisionText decodes data's first JSON value strictly: a member the contract does not
// know is an error.
func decodeRevisionText(data []byte) (revisionText, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var text revisionText
	err := decoder.Decode(&text)
	return text, err
}

// firstDifference is the path of the first member at or below path where given, a decoded JSON
// value, is not want, "" where they are one value. A member given lacks is a difference even where
// want's is null.
func firstDifference(path string, given, want any) string {
	switch want := want.(type) {
	case map[string]any:
		given, ok := given.(map[string]any)
		if !ok {
			return orRoot(path)
		}
		for _, name := range slices.Sorted(maps.Keys(want)) {
			value, ok := given[name]
			if !ok {
				return path + "." + name
			}
			if difference := firstDifference(path+"."+name, value, want[name]); difference != "" {
				return difference
			}
		}
		for _, name := range slices.Sorted(maps.Keys(given)) {
			if _, ok := want[name]; !ok {
				return path + "." + name
			}
		}
		return ""
	case []any:
		given, ok := given.([]any)
		if !ok || len(given) != len(want) {
			return orRoot(path)
		}
		for i := range want {
			if difference := firstDifference(fmt.Sprintf("%s[%d]", path, i), given[i], want[i]); difference != "" {
				return difference
			}
		}
		return ""
	default:
		if given != want {
			return orRoot(path)
		}
		return ""
	}
}

func orRoot(path string) string {
	if path == "" {
		return "."
	}
	return path
}
