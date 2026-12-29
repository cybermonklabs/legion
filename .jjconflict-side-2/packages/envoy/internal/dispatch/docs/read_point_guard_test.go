package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	readPointGuardProse = "Alpha paragraph holds enough words to edit without touching its neighbours.\n\n" +
		"Bravo paragraph holds enough words to edit without touching its neighbours.\n\n" +
		"Charlie paragraph holds enough words to edit without touching its neighbours.\n\n" +
		"Delta paragraph holds enough words to edit without touching its neighbours.\n"
	readPointGuardEcho         = "Echo paragraph holds enough words to edit without touching its neighbours."
	readPointGuardTyped        = "Typed by the browser, "
	readPointGuardNewParagraph = "Foxtrot paragraph a browser typed with no block id yet."
)

var (
	readPointGuardAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	errTookTheOperation = errors.New("the write took the operation")
)

func readPointGuardService(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, readPointGuardProse)
	return service, artifactID
}

func readPointGuardWarmService(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := readPointGuardService(t)
	readPointGuardLoadRoom(t, service, artifactID)
	return service, artifactID
}

func readPointGuardLoadRoom(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
}

func readPointGuardReplace(ctx context.Context, service *Service, artifactID, find, with string) error {
	_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, readPointGuardAgent, nil)
	return err
}

func readPointGuardBrowserTypes(t *testing.T, service *Service, artifactID, phrase, typed string) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident, so no browser can type into it")
	}
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync the browser from the room: %v", err)
	}
	synced := peer.StateVector()
	var run *crdt.YXmlText
	peer.GetXmlFragment(fragmentName).EachChild(func(_ int, child crdt.XMLNode) bool {
		element, isElement := child.(*crdt.YXmlElement)
		if !isElement {
			return true
		}
		element.EachChild(func(_ int, inner crdt.XMLNode) bool {
			if text, isText := inner.(*crdt.YXmlText); isText && strings.Contains(text.ToString(), phrase) {
				run = text
			}
			return run == nil
		})
		return run == nil
	})
	if run == nil {
		t.Fatalf("no text run of the room holds %q", phrase)
	}
	peer.Transact(func(txn *crdt.Transaction) {
		run.Insert(txn, 0, typed, nil)
	})
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(peer, synced), "peer"); err != nil {
		t.Fatalf("apply the browser's commit to the room: %v", err)
	}
}

func readPointGuardBrowserAddsParagraph(t *testing.T, service *Service, artifactID, text string) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident, so no browser can type into it")
	}
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync the browser from the room: %v", err)
	}
	synced := peer.StateVector()
	fragment := peer.GetXmlFragment(fragmentName)
	end := fragment.Len()
	peer.Transact(func(txn *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(txn, end, paragraph)
		run := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, run)
		run.Insert(txn, 0, text, nil)
	})
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(peer, synced), "peer"); err != nil {
		t.Fatalf("apply the browser's new paragraph to the room: %v", err)
	}
}

func readPointGuardRequireReleased(t *testing.T, what string, err error) {
	t.Helper()
	if errors.Is(err, errTookTheOperation) {
		t.Fatalf("%s: the write took the operation and would commit, want it released with errForkReleased", what)
	}
	if !errors.Is(err, errForkReleased) {
		t.Fatalf("%s: got %v, want errForkReleased", what, err)
	}
}

func readPointGuardReleasedWriteLeftNothing(t *testing.T, service *Service, artifactID string, versions int, browser string, agent ...string) {
	t.Helper()
	if now := latestVersionNumber(t, service, artifactID); now != versions {
		t.Errorf("the released write left version %d, want the document still at %d", now, versions)
	}
	live := documentText(t, service, artifactID)
	if !strings.Contains(live, browser) {
		t.Errorf("the room renders\n%s\nwant the browser's edit %q in it", live, browser)
	}
	stored := storedMarkdown(t, service.store, artifactID)
	for _, text := range agent {
		if strings.Contains(live, text) {
			t.Errorf("the room renders\n%s\nwant nothing of the released write, which wrote %q", live, text)
		}
		if strings.Contains(stored, text) {
			t.Errorf("the stored document renders\n%s\nwant nothing of the released write, which wrote %q", stored, text)
		}
	}
}

func readPointGuardReplay(t *testing.T, state []byte, updates [][]byte) *pmdoc.Node {
	t.Helper()
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		t.Fatalf("apply the state the write read: %v", err)
	}
	for index, update := range updates {
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			t.Fatalf("apply the write's update %d: %v", index, err)
		}
	}
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatalf("read the state the write read with its updates: %v", err)
	}
	return tree
}

func readPointGuardReplayMarkdown(t *testing.T, state []byte, updates [][]byte) string {
	t.Helper()
	markdown, err := documentMarkdown(readPointGuardReplay(t, state, updates))
	if err != nil {
		t.Fatalf("render the state the write read with its updates: %v", err)
	}
	return markdown
}

// TestAnOperationOverABlockWithNoIDThatABrowserTypedInIsReleased: a write's first operation edits a
// paragraph that has no block id yet, a browser then types in that paragraph, and the write's
// second operation edits the same paragraph. Each operation changes text inside that paragraph and
// no top-level block list.
func TestAnOperationOverABlockWithNoIDThatABrowserTypedInIsReleased(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointGuardService(t)
	closeDocumentRoom(t, service, artifactID)
	if err := AppendStoredChangeForTest(context.Background(), service.store, artifactID,
		func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			paragraph := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(txn, fragment.Len(), paragraph)
			run := crdt.NewYXmlText()
			paragraph.InsertText(txn, 0, run)
			run.Insert(txn, 0, readPointGuardEcho, nil)
			return nil
		}); err != nil {
		t.Fatalf("append the paragraph with no block id: %v", err)
	}
	readPointGuardLoadRoom(t, service, artifactID)
	versions := latestVersionNumber(t, service, artifactID)

	err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointGuardReplace(ctx, service, artifactID, "Echo paragraph holds", "Echo paragraph now holds"); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		readPointGuardBrowserTypes(t, service, artifactID, "Echo paragraph holds", readPointGuardTyped)
		if err := readPointGuardReplace(ctx, service, artifactID, "Echo paragraph now holds", "Echo paragraph now holds two edits and"); err != nil {
			return err
		}
		return errTookTheOperation
	})
	readPointGuardRequireReleased(t, "the second operation over the paragraph with no block id", err)
	readPointGuardReleasedWriteLeftNothing(t, service, artifactID, versions,
		readPointGuardTyped+"Echo paragraph holds", "Echo paragraph now holds")
}

// TestAConditionalReplacementOverABrowserEditSinceItsReadIsReleased: a conditional ReplaceText
// whose replacement changes the Bravo paragraph meets a browser's edit of that paragraph made
// between the write's read and its operation, once on a warm room, where the browser's commit sends
// the write to its stored state, and once on a cold document whose room a browser opens after the
// write's read.
func TestAConditionalReplacementOverABrowserEditSinceItsReadIsReleased(t *testing.T) {
	t.Parallel()
	const replaced = "Bravo paragraph as the agent wrote it holds enough words"
	for _, cold := range []bool{false, true} {
		name := "a warm room"
		if cold {
			name = "a cold document"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointGuardWarmService(t)
			markdown := strings.Replace(documentText(t, service, artifactID), "Bravo paragraph holds enough words", replaced, 1)
			if cold {
				closeDocumentRoom(t, service, artifactID)
			}
			precondition := liveDocumentToken(t, service, artifactID)
			versions := latestVersionNumber(t, service, artifactID)
			service.afterForkRead = onFirst(artifactID, func() {
				if cold {
					readPointGuardLoadRoom(t, service, artifactID)
				}
				readPointGuardBrowserTypes(t, service, artifactID, "Bravo paragraph holds", readPointGuardTyped)
			})

			err := joinedWrite(service, func(ctx context.Context) error {
				if _, err := service.ReplaceText(ctx, artifactID, markdown, readPointGuardAgent, precondition); err != nil {
					return err
				}
				return errTookTheOperation
			})
			service.afterForkRead = nil
			readPointGuardRequireReleased(t, "the conditional replacement", err)
			readPointGuardReleasedWriteLeftNothing(t, service, artifactID, versions,
				readPointGuardTyped+"Bravo paragraph holds", replaced)
		})
	}
}

// TestABrowsersNewParagraphReleasesNoOperationThatKeepsTheBlockList: a write's first operation
// edits Alpha, a browser then types a new paragraph that has no block id and that no operation of
// the write touches, and the write's second operation edits Bravo. Both edits land, and the write's
// version is the state it read with its own two updates.
func TestABrowsersNewParagraphReleasesNoOperationThatKeepsTheBlockList(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointGuardWarmService(t)
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident")
	}
	state := crdt.EncodeStateAsUpdateV1(room, nil)

	var version int
	var updates [][]byte
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointGuardReplace(ctx, service, artifactID, "Alpha paragraph holds", "Alpha paragraph now holds"); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		readPointGuardBrowserAddsParagraph(t, service, artifactID, readPointGuardNewParagraph)
		if err := readPointGuardReplace(ctx, service, artifactID, "Bravo paragraph holds", "Bravo paragraph now holds"); err != nil {
			return fmt.Errorf("the second operation: %w", err)
		}
		if write := joinedLiveWrite(ctx, artifactID); write != nil {
			updates = slices.Clone(write.updates)
		}
		result, err := service.SnapshotVersion(ctx, artifactID, readPointGuardAgent)
		if err != nil {
			return fmt.Errorf("the version: %w", err)
		}
		version = result.Version.Number
		return nil
	}); err != nil {
		t.Fatalf("the write of two operations beside the browser's new paragraph: %v", err)
	}
	if len(updates) != 2 {
		t.Fatalf("the write recorded %d updates, want one for each of its two operations", len(updates))
	}
	want := readPointGuardReplayMarkdown(t, state, updates)
	if got := versionMarkdown(t, service.store, artifactID, version); got != want {
		t.Errorf("version %d renders\n%s\nwant the state the write read with its own updates\n%s", version, got, want)
	}
	live := documentText(t, service, artifactID)
	for _, text := range []string{"Alpha paragraph now holds", "Bravo paragraph now holds", readPointGuardNewParagraph} {
		if !strings.Contains(live, text) {
			t.Errorf("the room renders\n%s\nwant %q in it", live, text)
		}
	}
}
