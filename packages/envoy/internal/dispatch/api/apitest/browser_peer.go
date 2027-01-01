//go:build testhooks

package apitest

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type ServedSockets struct {
	mu       sync.Mutex
	Finished map[string]chan struct{}
	Next     atomic.Int64
}

const SocketHeader = "X-Test-Socket"

func (s *ServedSockets) Serve(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		done := make(chan struct{})
		s.mu.Lock()
		s.Finished[r.Header.Get(SocketHeader)] = done
		s.mu.Unlock()
		defer close(done)
		next(w, r)
	}
}

func (s *ServedSockets) Done(id string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Finished[id]
}

type SyncedPeer struct {
	WsURL      string
	Sockets    *ServedSockets
	Headers    http.Header
	ArtifactID string
	Doc        *crdt.Doc

	Mu       sync.Mutex
	Conn     *docstest.Peer
	SocketID string
	scope    string
}

func BrowserPageQuery() string {
	return "schema_version=" + strconv.Itoa(pmdoc.SchemaVersion()) + "&schema_creatable=" + strconv.Itoa(pmdoctest.MarkdownAnswersSchemaCreatable)
}

func ConnectBrowserPeer(t *testing.T, documentService *docs.Service, artifactID string) *SyncedPeer {
	t.Helper()
	sockets := &ServedSockets{Finished: make(map[string]chan struct{})}
	server := httptest.NewServer(sockets.Serve(documentService.ServeHTTP))
	testcleanup.Add(t, server.Close)
	peer := &SyncedPeer{
		WsURL: "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID, Sockets: sockets,
		Headers: http.Header{"X-Dispatch-User": []string{"alice"}}, ArtifactID: artifactID, Doc: crdt.New(),
	}
	peer.Connect(t)
	return peer
}

func (p *SyncedPeer) Connect(t *testing.T) {
	t.Helper()
	socketID := strconv.FormatInt(p.Sockets.Next.Add(1), 10)
	headers := p.Headers.Clone()
	headers.Set(SocketHeader, socketID)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	conn := docstest.Dial(t, p.WsURL+"?"+BrowserPageQuery(), headers, p.ArtifactID, p.Doc)
	scope, err := conn.AwaitAuthentication(t, version)
	if err != nil {
		t.Fatalf("authenticate browser peer: %v", err)
	}
	p.Mu.Lock()
	p.Conn = conn
	p.SocketID = socketID
	p.scope = scope
	p.Mu.Unlock()
	p.Barrier(t)
}

func (p *SyncedPeer) Connection() *docstest.Peer {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	return p.Conn
}

func (p *SyncedPeer) Barrier(t *testing.T) {
	t.Helper()
	conn := p.Connection()
	for len(conn.Answers) > 0 {
		<-conn.Answers
	}
	asking, stale := true, 0
	testwait.Until(t, "the room to answer with a state holding everything the browser peer sent (answers that did not)", func() (int, bool) {
		if asking {
			if err := conn.AskForDocument(); err != nil {
				t.Fatalf("send browser peer sync step 1: %v", err)
			}
			asking = false
		}
		select {
		case answer := <-conn.Answers:
			if p.roomHolds(t, answer) {
				return stale, true
			}
			stale++
			asking = true
		case <-conn.Ended:
			t.Fatal("browser peer connection closed before the room answered its sync")
		default:
		}
		return stale, false
	})
}

func (p *SyncedPeer) roomHolds(t *testing.T, answer [][]byte) bool {
	t.Helper()
	room, err := docspeer.AnswerDoc(answer)
	if err != nil {
		t.Fatalf("decode the room's answer: %v", err)
	}
	before := crdt.EncodeStateAsUpdateV1(room, nil)
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(p.Doc, nil), nil); err != nil {
		t.Fatalf("apply the browser peer's document to the room's state: %v", err)
	}
	return bytes.Equal(before, crdt.EncodeStateAsUpdateV1(room, nil))
}

func (p *SyncedPeer) Reconnect(t *testing.T) {
	t.Helper()
	p.CloseAndWait(t)
	p.Connect(t)
}

func (p *SyncedPeer) CloseAndWait(t *testing.T) {
	t.Helper()
	p.Close()
	p.AwaitLetGo(t)
}

func (p *SyncedPeer) AwaitLetGo(t *testing.T) {
	t.Helper()
	p.Mu.Lock()
	socketID := p.SocketID
	p.Mu.Unlock()
	testwait.Receive(t, "the document server to let go of the browser peer's connection", p.Sockets.Done(socketID))
}

func (p *SyncedPeer) Close() {
	if conn := p.Connection(); conn != nil {
		conn.Close()
	}
}

func (p *SyncedPeer) Edit(t *testing.T, change func(*pmdoc.Node) error) {
	t.Helper()
	p.Transact(t, TreeChange(change))
}

func TreeChange(change func(*pmdoc.Node) error) func(*crdt.Transaction, *crdt.YXmlFragment) error {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			return err
		}
		if err := change(tree); err != nil {
			return err
		}
		return pmdoc.Update(txn, fragment, tree)
	}
}

func (p *SyncedPeer) Transact(t *testing.T, change func(*crdt.Transaction, *crdt.YXmlFragment) error) {
	t.Helper()
	p.Mu.Lock()
	scope := p.scope
	p.Mu.Unlock()
	if scope != "read-write" {
		t.Fatalf("browser peer edit: the room admitted the peer's page (%s) with scope %q, so it takes no edit", BrowserPageQuery(), scope)
	}
	p.Send(t, change)
}

func (p *SyncedPeer) Send(t *testing.T, change func(*crdt.Transaction, *crdt.YXmlFragment) error) {
	t.Helper()
	fragment := p.Doc.GetXmlFragment("prosemirror")
	var changeErr error
	update := docspeer.Transact(p.Doc, func(txn *crdt.Transaction) {
		changeErr = change(txn, fragment)
	})
	if changeErr != nil || update == nil {
		t.Fatalf("browser peer edit: update=%d bytes err=%v", len(update), changeErr)
	}
	if err := p.Connection().Write(ygsync.EncodeUpdate(update)); err != nil {
		t.Fatalf("send browser peer update: %v", err)
	}
}

func (p *SyncedPeer) AppendParagraph(t *testing.T, text string) {
	t.Helper()
	p.Edit(t, ParagraphAppended(t, text))
}

func ParagraphAppended(t *testing.T, text string) func(*pmdoc.Node) error {
	t.Helper()
	typed, err := pmdoc.Parse(text)
	if err != nil {
		t.Fatalf("parse browser paragraph: %v", err)
	}
	return func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, typed.Children...)
		return nil
	}
}

func (p *SyncedPeer) AppendToFirstParagraph(t *testing.T, text string) {
	t.Helper()
	p.Edit(t, func(tree *pmdoc.Node) error {
		if len(tree.Children) == 0 || len(tree.Children[0].Children) == 0 {
			return errors.New("browser peer document has no text to type after")
		}
		runs := tree.Children[0].Children
		runs[len(runs)-1].Text += text
		return nil
	})
}

func ReplaceTextAsABrowserDoes(t *testing.T, documentService *docs.Service, artifactID, find, with string) {
	t.Helper()
	peer := ConnectBrowserPeer(t, documentService, artifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		if !ReplaceInTextRun(tree, find, with) {
			return fmt.Errorf("no text run of the browser peer's document holds %q", find)
		}
		return nil
	})
	peer.Barrier(t)
}

func ReplaceInTextRun(node *pmdoc.Node, find, with string) bool {
	for index, child := range node.Children {
		if child.Type != "text" {
			if ReplaceInTextRun(child, find, with) {
				return true
			}
			continue
		}
		before, after, found := strings.Cut(child.Text, find)
		if !found {
			continue
		}
		if child.Text = before + with + after; child.Text == "" {
			node.Children = slices.Delete(node.Children, index, index+1)
		}
		return true
	}
	return false
}

func (p *SyncedPeer) AssertProjection(t *testing.T, markID string, want map[string]any) {
	t.Helper()
	got, _ := p.Doc.GetMap("marks").Get(markID)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("browser peer projection of %s = %#v, want %#v", markID, got, want)
	}
}

func (p *SyncedPeer) AssertTextLacks(t *testing.T, text string) {
	t.Helper()
	if got := RenderDocument(t, p.Doc); strings.Contains(got, text) {
		t.Fatalf("browser peer document = %q, holds %q", got, text)
	}
}
