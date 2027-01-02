package copyrules

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
)

func storedDispatchEvent(t *testing.T, event string) []byte {
	t.Helper()
	data, err := json.Marshal(map[string]string{"topic": "notifications.role.ACME.reviewer", "source": "dispatch", "payload": event})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func readerOf(project string) frameprojects.Reader {
	return frameprojects.Reader{Sees: func(asked string) bool { return asked == project }}
}

func TestTheCutPassesATextWithNothingToCutAsItIs(t *testing.T) {
	t.Parallel()
	data := storedDispatchEvent(t, `{"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"alice"},"payload":{"blocked_by":["PRIV-2","ACME-3"]}}`)
	projected, err := Cut(frameprojects.Read(data), frameprojects.Reader{Sees: func(string) bool { return true }, SeesUnplaced: func() bool { return true }})
	if err != nil || projected != nil {
		t.Fatalf("Cut for a reader of every project = %s, %v; want no projected body and no error", projected, err)
	}
}

func TestTheCutProjectsTheBodyOfAReaderWhoMayNotSeeAProject(t *testing.T) {
	t.Parallel()
	data := storedDispatchEvent(t, `{"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"alice"},"payload":{"blocked_by":["PRIV-2","ACME-3"]}}`)
	projected, err := Cut(frameprojects.Read(data), readerOf("ACME"))
	if err != nil || projected == nil || bytes.Contains(projected, []byte("PRIV-2")) || !bytes.Contains(projected, []byte("ACME-3")) {
		t.Fatalf("Cut for a reader of ACME alone = %s, %v; want a body without PRIV-2 that keeps ACME-3", projected, err)
	}
	if !json.Valid(projected) {
		t.Fatalf("the projected body %s is no JSON", projected)
	}
}

func TestTheCutOfATextItCannotReadIsUnread(t *testing.T) {
	t.Parallel()
	data := storedDispatchEvent(t, `{"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"alice"},"payload":{"blocked_by":["PRIV-2"]}}`)
	twice := append(bytes.TrimSuffix(bytes.Clone(data), []byte("}")), `,"x":1,"X":2}`...)
	if projected, err := Cut(frameprojects.Read(twice), readerOf("ACME")); !errors.Is(err, roleframe.ErrAmbiguousKey) || projected != nil {
		t.Fatalf("Cut of a text with an ambiguous key = %s, %v; want no body and %v", projected, err, roleframe.ErrAmbiguousKey)
	}
	unplaced := storedDispatchEvent(t, "no event")
	if projected, err := Cut(frameprojects.Read(unplaced), readerOf("ACME")); !errors.Is(err, frameprojects.ErrDispatchProjectUnread) || projected != nil {
		t.Fatalf("Cut of a Dispatch message of no known project = %s, %v; want no body and %v", projected, err, frameprojects.ErrDispatchProjectUnread)
	}
}
