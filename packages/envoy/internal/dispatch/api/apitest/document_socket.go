//go:build testhooks

package apitest

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TokenMessageScope(t *testing.T, peer *SyncedPeer) string {
	t.Helper()
	var scope string
	var err error
	testwait.Returns(t, "the room's answer to the socket's token message", func() {
		scope, err = peer.Connection().Authenticate(strconv.Itoa(pmdoc.SchemaVersion()), math.MaxInt64)
	})
	if err != nil {
		t.Fatalf("the socket's token message: %v", err)
	}
	return scope
}

func RequireEditStored(t *testing.T, database *store.Store, peer *SyncedPeer, room, text string) {
	t.Helper()
	peer.AppendParagraph(t, text)
	testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("the edit %q to be stored (the stored document)", text), func() (string, bool) {
		stored := StoredDocumentText(t, database, room)
		return stored, strings.Contains(stored, text)
	})
}

func RequireEditDropped(t *testing.T, database *store.Store, peer *SyncedPeer, room, text string) {
	t.Helper()
	connection := peer.Connection()
	for len(connection.Answers) > 0 {
		<-connection.Answers
	}
	peer.Send(t, TreeChange(ParagraphAppended(t, text)))
	if err := connection.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document after the edit: %v", err)
	}
	answer := testwait.Receive(t, "the room's answer to a request for its document sent after the edit", connection.Answers)
	answered, err := docspeer.AnswerDoc(answer)
	if err != nil {
		t.Fatalf("decode the room's document: %v", err)
	}
	if held := RenderDocument(t, answered); strings.Contains(held, text) {
		t.Fatalf("the room took the edit %q from a read-only socket: it holds %q", text, held)
	}
	if stored := StoredDocumentText(t, database, room); strings.Contains(stored, text) {
		t.Fatalf("the edit %q from a read-only socket was stored: %q", text, stored)
	}
}
