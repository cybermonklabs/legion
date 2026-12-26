package api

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

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type servedSockets struct {
	mu       sync.Mutex
	finished map[string]chan struct{}
	next     atomic.Int64
}

const socketHeader = "X-Test-Socket"

func (s *servedSockets) serve(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		done := make(chan struct{})
		s.mu.Lock()
		s.finished[r.Header.Get(socketHeader)] = done
		s.mu.Unlock()
		defer close(done)
		next(w, r)
	}
}

func (s *servedSockets) done(id string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finished[id]
}

type syncedPeer struct {
	wsURL      string
	sockets    *servedSockets
	headers    http.Header
	artifactID string
	doc        *crdt.Doc

	mu       sync.Mutex
	conn     *docstest.Peer
	socketID string
	scope    string
}

// A page whose creatable version is the release before's (pmdoctest.MarkdownAnswersSchemaCreatable)
// is writable on a fleet of this build alone and beside that release (registerTwoBuilds), as a page
// creating nothing past that release's version is in a roll (docs' schemaFleet.admits); a page of
// this build creates past it, and is read-only beside it.
func browserPageQuery() string {
	return "schema_version=" + strconv.Itoa(pmdoc.SchemaVersion()) + "&schema_creatable=" + strconv.Itoa(pmdoctest.MarkdownAnswersSchemaCreatable)
}

func connectBrowserPeer(t *testing.T, documentService *docs.Service, artifactID string) *syncedPeer {
	t.Helper()
	sockets := &servedSockets{finished: make(map[string]chan struct{})}
	server := httptest.NewServer(sockets.serve(documentService.ServeHTTP))
	testcleanup.Add(t, server.Close)
	peer := &syncedPeer{
		wsURL: "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID, sockets: sockets,
		headers: http.Header{"X-Dispatch-User": []string{"alice"}}, artifactID: artifactID, doc: crdt.New(),
	}
	peer.connect(t)
	return peer
}

func (p *syncedPeer) connect(t *testing.T) {
	t.Helper()
	socketID := strconv.FormatInt(p.sockets.next.Add(1), 10)
	headers := p.headers.Clone()
	headers.Set(socketHeader, socketID)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	conn := docstest.Dial(t, p.wsURL+"?"+browserPageQuery(), headers, p.artifactID, p.doc)
	scope, err := conn.AwaitAuthentication(t, version)
	if err != nil {
		t.Fatalf("authenticate browser peer: %v", err)
	}
	p.mu.Lock()
	p.conn = conn
	p.socketID = socketID
	p.scope = scope
	p.mu.Unlock()
	p.barrier(t)
}

func (p *syncedPeer) connection() *docstest.Peer {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.conn
}

func (p *syncedPeer) barrier(t *testing.T) {
	t.Helper()
	conn := p.connection()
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

func (p *syncedPeer) roomHolds(t *testing.T, answer [][]byte) bool {
	t.Helper()
	room, err := docspeer.AnswerDoc(answer)
	if err != nil {
		t.Fatalf("decode the room's answer: %v", err)
	}
	before := crdt.EncodeStateAsUpdateV1(room, nil)
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(p.doc, nil), nil); err != nil {
		t.Fatalf("apply the browser peer's document to the room's state: %v", err)
	}
	return bytes.Equal(before, crdt.EncodeStateAsUpdateV1(room, nil))
}

func (p *syncedPeer) reconnect(t *testing.T) {
	t.Helper()
	p.closeAndWait(t)
	p.connect(t)
}

func (p *syncedPeer) closeAndWait(t *testing.T) {
	t.Helper()
	p.close()
	p.awaitLetGo(t)
}

func (p *syncedPeer) awaitLetGo(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	socketID := p.socketID
	p.mu.Unlock()
	testwait.Receive(t, "the document server to let go of the browser peer's connection", p.sockets.done(socketID))
}

func (p *syncedPeer) close() {
	if conn := p.connection(); conn != nil {
		conn.Close()
	}
}

func (p *syncedPeer) edit(t *testing.T, change func(*pmdoc.Node) error) {
	t.Helper()
	p.transact(t, treeChange(change))
}

func treeChange(change func(*pmdoc.Node) error) func(*crdt.Transaction, *crdt.YXmlFragment) error {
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

func (p *syncedPeer) transact(t *testing.T, change func(*crdt.Transaction, *crdt.YXmlFragment) error) {
	t.Helper()
	p.mu.Lock()
	scope := p.scope
	p.mu.Unlock()
	// A room that admitted the peer read-only drops the update, and a test waiting for it would wait
	// until the test binary's deadline, so the edit fails at once with the room's answer; a test of
	// that drop sends through send.
	if scope != "read-write" {
		t.Fatalf("browser peer edit: the room admitted the peer's page (%s) with scope %q, so it takes no edit", browserPageQuery(), scope)
	}
	p.send(t, change)
}

func (p *syncedPeer) send(t *testing.T, change func(*crdt.Transaction, *crdt.YXmlFragment) error) {
	t.Helper()
	fragment := p.doc.GetXmlFragment("prosemirror")
	var changeErr error
	update := docspeer.Transact(p.doc, func(txn *crdt.Transaction) {
		changeErr = change(txn, fragment)
	})
	if changeErr != nil || update == nil {
		t.Fatalf("browser peer edit: update=%d bytes err=%v", len(update), changeErr)
	}
	if err := p.connection().Write(ygsync.EncodeUpdate(update)); err != nil {
		t.Fatalf("send browser peer update: %v", err)
	}
}

func (p *syncedPeer) appendParagraph(t *testing.T, text string) {
	t.Helper()
	p.edit(t, paragraphAppended(t, text))
}

func paragraphAppended(t *testing.T, text string) func(*pmdoc.Node) error {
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

func (p *syncedPeer) appendToFirstParagraph(t *testing.T, text string) {
	t.Helper()
	p.edit(t, func(tree *pmdoc.Node) error {
		if len(tree.Children) == 0 || len(tree.Children[0].Children) == 0 {
			return errors.New("browser peer document has no text to type after")
		}
		runs := tree.Children[0].Children
		runs[len(runs)-1].Text += text
		return nil
	})
}

func replaceTextAsABrowserDoes(t *testing.T, documentService *docs.Service, artifactID, find, with string) *syncedPeer {
	t.Helper()
	peer := connectBrowserPeer(t, documentService, artifactID)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(tree *pmdoc.Node) error {
		if !replaceInTextRun(tree, find, with) {
			return fmt.Errorf("no text run of the browser peer's document holds %q", find)
		}
		return nil
	})
	peer.barrier(t)
	return peer
}

// The release before stored the peer's tree as it stands, where this build stores its nearest
// spelling (pmdoc.Spell), which reads back: the bytes a document of that release still holds are
// the release before's.
func (p *syncedPeer) requireRefusedAsTheReleaseBeforeWritesIt(t *testing.T, reason string) {
	t.Helper()
	tree, err := pmdoc.Read(p.doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the browser peer's tree: %v", err)
	}
	base, err := pmdoc.LossyAsBaseBytes(tree)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pmdoc.ParseForWrite(base, nil); err == nil || !strings.Contains(err.Error(), reason) {
		t.Fatalf("the browser's text as the release before writes it, %q, returned %v, want its refusal for %q", base, err, reason)
	}
}

func replaceInTextRun(node *pmdoc.Node, find, with string) bool {
	for index, child := range node.Children {
		if child.Type != "text" {
			if replaceInTextRun(child, find, with) {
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

func (p *syncedPeer) assertProjection(t *testing.T, markID string, want map[string]any) {
	t.Helper()
	got, _ := p.doc.GetMap("marks").Get(markID)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("browser peer projection of %s = %#v, want %#v", markID, got, want)
	}
}

func (p *syncedPeer) assertTextLacks(t *testing.T, text string) {
	t.Helper()
	if got := renderDocument(t, p.doc); strings.Contains(got, text) {
		t.Fatalf("browser peer document = %q, holds %q", got, text)
	}
}
