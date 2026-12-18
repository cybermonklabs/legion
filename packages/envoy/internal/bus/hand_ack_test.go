package bus

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// handAckTexts are the bodies of a JetStream acknowledgement sent to a delivery's reply subject
// (+ACK, -NAK, +WPI, +TERM, +NXT) and the prefix of the reply subject nats-server delivers a
// durable's messages with ($JS.ACK). A string literal that holds one builds or reads a hand
// acknowledgement.
var handAckTexts = []string{"+ACK", "-NAK", "+WPI", "+TERM", "+NXT", "$JS.ACK"}

// handAck is one string literal of a non-test file of the package that holds a handAckTexts entry,
// as the source writes it.
type handAck struct {
	file    string
	literal string
}

// keptHandAcks is each hand acknowledgement the package may hold, with the change that deletes it.
// No other bus operation acknowledges a JetStream message by hand.
var keptHandAcks = []struct {
	handAck
	owner string
}{
	{handAck{file: "session_pull.go", literal: `"$JS.ACK."`}, "INFRA-7058, the session relay's removal"},
}

func TestNoBusOperationAcknowledgesAJetStreamMessageByHand(t *testing.T) {
	t.Parallel()
	found := handAcksIn(t, ".")
	var kept []handAck
	for _, entry := range keptHandAcks {
		kept = append(kept, entry.handAck)
		if !slices.Contains(found, entry.handAck) {
			t.Errorf("the kept hand acknowledgement %s in %s (%s) is no longer there: take it off keptHandAcks", entry.literal, entry.file, entry.owner)
		}
	}
	for _, ack := range found {
		if !slices.Contains(kept, ack) {
			t.Errorf("%s writes the hand acknowledgement %s: a bus operation acknowledges through nats.go's jetstream package", ack.file, ack.literal)
		}
	}
}

// handAcksIn is every string literal of the non-test Go files in dir that holds a handAckTexts
// entry, in file order.
func handAcksIn(t *testing.T, dir string) []handAck {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var found []handAck
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if ok && literal.Kind == token.STRING && slices.ContainsFunc(handAckTexts, func(text string) bool {
				return strings.Contains(literal.Value, text)
			}) {
				found = append(found, handAck{file: name, literal: literal.Value})
			}
			return true
		})
	}
	return found
}
