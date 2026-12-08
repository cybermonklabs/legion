package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The new-document limit (pmdoc.MaxDocumentBytes and pmdoc.MaxDocumentElements, as an upload's
// parse weighs a document, pmdoc.MeasureDocument) bounds what SeedText makes new, not what browser
// edits grow a document to: no browser edit is weighed (docs' growth.go). So production holds
// documents past that limit - at production-10x the largest of INFRA-3149's copy, 56,000 blocks -
// and the seed grows each such document as a browser grows one (growLiveDocument)
// and prints one `shape-seed-document {json}` line for it (documentLine).

// documentLinePrefix begins the one line the seed prints for each document it grows past the
// new-document limit: `shape-seed-document {json}` (documentLine).
const documentLinePrefix = "shape-seed-document "

// unnamedShape is what a shape-seed-document line names as its shape where the seed was handed a
// counts file and no shape's name: a direct `--counts <file>` seed, or a test's own document.
const unnamedShape = "unnamed counts"

// liveFragment is the shared XML fragment a document's live state holds its tree in: the fragment
// the browser editor binds and the document service reads and writes (docs' fragmentName, which
// the package does not export). Every grown document is read back through the service's own
// decode and checked against its markdown (readGrownDocument), so an edit written into any other
// fragment fails its seed.
const liveFragment = "prosemirror"

// growBlocksPerUpdate is how many paragraphs one editing-room update of a grown document adds, a
// paste of a few pages: a function of nothing but the plan, as every value the seed chooses is.
const growBlocksPerUpdate = 512

// residentSample is how often the seed reads its resident memory while it grows a document, where
// the kernel keeps no peak it can reset (residentWatch).
const residentSample = 10 * time.Millisecond

// documentLine is one shape-seed-document line. Shape is unnamedShape where the seed was handed
// none, and NewDocumentBlocks the blocks the document was made new with. Seconds, and the peak
// resident memory with how it was read (residentWatch), span its making to the end of its
// settlement. Blocks, StructCount (the structs ygo decoded) and the rendering's bytes and weight
// are read back from its stored state (readGrownDocument), and the limits are a new document's.
// RenderingElements is a count, or "more than <limit>" where the upload's parse stopped past the
// limit, as a grown document's does.
type documentLine struct {
	Shape             string          `json:"shape"`
	Document          string          `json:"document"`
	ArtifactID        string          `json:"artifact_id"`
	Blocks            int             `json:"blocks"`
	NewDocumentBlocks int             `json:"new_document_blocks"`
	EditingRoom       editingRoomLine `json:"editing_room_updates"`
	Seconds           float64         `json:"seconds"`
	PeakRSSBytes      int64           `json:"peak_rss_bytes"`
	PeakRSSRead       string          `json:"peak_rss_read"`
	StructCount       int             `json:"struct_count"`
	RenderingBytes    int             `json:"rendering_bytes"`
	RenderingElements any             `json:"rendering_elements"`
	ElementLimit      int             `json:"element_limit"`
	ByteLimit         int             `json:"byte_limit"`
}

// editingRoomLine is a grown document's editing-room updates: the client the seed wrote them as,
// how many there are, and the versions the store answered it stored the first and the last at.
type editingRoomLine struct {
	Client       uint64 `json:"client"`
	Updates      int    `json:"updates"`
	FirstVersion int64  `json:"first_version"`
	LastVersion  int64  `json:"last_version"`
}

// heavierThanNew is whether markdown weighs more than one new document may: past either of an
// upload's limits, as SeedText weighs a new document's rendering.
func heavierThanNew(markdown string) bool {
	size := pmdoc.MeasureDocument(markdown)
	return size.TooLong() || size.TooHeavy()
}

// newDocumentBlocks is the most of the first blocks paragraphs of copy document number one new
// document may hold: the longest run of them from the first whose markdown is no heavier than a
// new document may be (heavierThanNew). Each paragraph adds to the weight, so the runs that fit are
// those below the first that does not.
func newDocumentBlocks(number, blocks int) int {
	return sort.Search(blocks+1, func(count int) bool {
		return heavierThanNew(copyDocumentMarkdown(number, count))
	}) - 1
}

// editingClient is the client id a grown document's editing-room updates are written as: a
// function of the document's id, which the plan sets, so two seeds of one counts file write the
// same updates. Yjs draws a client id of 32 bits (yjs' generateNewClientId), and so does this.
func editingClient(document documentPlan) crdt.ClientID {
	sum := sha256.Sum256([]byte("shape editing client:" + document.ID))
	return crdt.ClientID(max(binary.BigEndian.Uint32(sum[:4]), 1))
}

// growLiveDocument writes document index, a copy's document whose markdown weighs more than a new
// document may (heavierThanNew), as a real document grows past that limit, and prints its
// shape-seed-document line:
//
//  1. It makes the document new (createLiveDocument) with the most of its paragraphs one new
//     document may hold (newDocumentBlocks), in one version: a removable document through the
//     upload's shared steps (docs.QueueNewArtifact, docs.WriteDocumentText, api.QueueArtifactEvent),
//     a spec in its issue's create, or a role
//     document on the seed's own path. None arms a settlement while step 2 still appends.
//  2. It adds the rest as editing-room updates (appendEditingRoomUpdates).
//  3. Once every update is stored, it has the service settle the document (settleShapeDocuments),
//     which mints the ids of the blocks the updates added, stores them and writes the document's
//     version of the whole text.
//  4. It reads the stored state back (readGrownDocument): the blocks, the rendering and the
//     structs, each checked against the plan.
//
// The seconds and the peak resident memory of its line are those of steps 1 to 3. A line it
// cannot write fails the seed, naming the document.
func (r *seedRun) growLiveDocument(ctx context.Context, index int) error {
	document := r.plan.documents[index]
	live := document.LiveSpec
	if live.CopyNumber == 0 {
		return fmt.Errorf("document %s weighs more than a new document may, and only a copy's document grows past that limit", document.RefKey)
	}
	if r.editingRoom == nil {
		return fmt.Errorf("document %s weighs more than a new document may, and the run holds no editing room's store to grow it through", document.RefKey)
	}
	made := newDocumentBlocks(live.CopyNumber, live.Blocks)
	watch, err := watchResident()
	if err != nil {
		return fmt.Errorf("document %s: read the seed's resident memory for its shape-seed-document line: %w", document.RefKey, err)
	}
	started := time.Now()
	grown, err := r.growAndSettle(ctx, index, made)
	took := time.Since(started)
	peak, read := watch.end()
	if err != nil {
		return fmt.Errorf("grow document %s past the new-document limit: %w", document.RefKey, err)
	}
	line := documentLine{
		Shape: r.shape, Document: document.RefKey, ArtifactID: document.ID,
		NewDocumentBlocks: made, EditingRoom: grown,
		Seconds:      math.Round(took.Seconds()*1000) / 1000,
		PeakRSSBytes: peak, PeakRSSRead: read,
		ElementLimit: pmdoc.MaxDocumentElements, ByteLimit: pmdoc.MaxDocumentBytes,
	}
	if line.Shape == "" {
		line.Shape = unnamedShape
	}
	if err := r.readGrownDocument(ctx, document, &line); err != nil {
		return fmt.Errorf("read back grown document %s: %w", document.RefKey, err)
	}
	encoded, err := json.Marshal(line)
	if err != nil {
		return fmt.Errorf("encode the shape-seed-document line of %s: %w", document.RefKey, err)
	}
	if _, err := fmt.Fprintf(r.out, "%s%s\n", documentLinePrefix, encoded); err != nil {
		return fmt.Errorf("print the shape-seed-document line of %s: %w", document.RefKey, err)
	}
	return nil
}

// growAndSettle is growLiveDocument's steps 1 to 3 for document index, made new with its first
// made paragraphs, and answers its editing-room updates.
func (r *seedRun) growAndSettle(ctx context.Context, index, made int) (editingRoomLine, error) {
	document := r.plan.documents[index]
	live := document.LiveSpec
	if err := r.createLiveDocument(ctx, index, copyDocumentMarkdown(live.CopyNumber, made)); err != nil {
		return editingRoomLine{}, fmt.Errorf("make it new with %d of its %d blocks: %w", made, live.Blocks, err)
	}
	grown, err := r.appendEditingRoomUpdates(ctx, index, made)
	if err != nil {
		return editingRoomLine{}, err
	}
	if err := r.settleShapeDocuments(ctx, settleBound(live.Blocks), document.ID); err != nil {
		return editingRoomLine{}, err
	}
	return grown, nil
}

// appendEditingRoomUpdates appends paragraphs from on of copy document index to its stored
// history, growBlocksPerUpdate at a time, each as one editing-room update that changes the
// document's content, through the store call a browser's update takes (docs' websocket.go calls
// PgVersioned.AppendUpdatesWithCredit), observed at the document's own time plus a second for each
// update. Its editing client (editingClient) opens the stored state and writes each update through
// pmdoc.Update, with no block id: the settlement mints those. The client is private and takes no
// remote update, so the tree it reads once before the first update, extended with each update's
// paragraphs, is the tree its fragment holds.
func (r *seedRun) appendEditingRoomUpdates(ctx context.Context, index, from int) (editingRoomLine, error) {
	document := r.plan.documents[index]
	live := document.LiveSpec
	loaded, err := r.editingRoom.Load(ctx, document.ID)
	if err != nil {
		return editingRoomLine{}, fmt.Errorf("open the document in the editing room: %w", err)
	}
	client := editingClient(document)
	editor := crdt.New(crdt.WithClientID(client))
	if err := crdt.ApplyUpdateV1(editor, loaded.Update, nil); err != nil {
		return editingRoomLine{}, fmt.Errorf("open the document in the editing room: %w", err)
	}
	fragment := editor.GetXmlFragment(liveFragment)
	tree, err := pmdoc.Read(fragment)
	if err != nil {
		return editingRoomLine{}, fmt.Errorf("read the editing room's tree: %w", err)
	}
	observed := r.plan.rowTime(index, len(r.plan.documents))
	grown := editingRoomLine{Client: uint64(client)}
	for next := from; next < live.Blocks; next += growBlocksPerUpdate {
		end := min(next+growBlocksPerUpdate, live.Blocks)
		added, err := pmdoc.Parse(copyDocumentParagraphs(live.CopyNumber, next, end))
		if err != nil {
			return editingRoomLine{}, fmt.Errorf("parse paragraphs %d to %d: %w", next+1, end, err)
		}
		for _, block := range added.Children {
			// These freshly parsed paragraphs carry no malformed attributes from Yjs.
			block.Attrs.BlockID = pmdoc.Attr[string]{}
		}
		tree.Children = append(tree.Children, added.Children...)
		before := editor.StateVector()
		var written error
		editor.Transact(func(txn *crdt.Transaction) { written = pmdoc.Update(txn, fragment, tree) })
		if written != nil {
			return editingRoomLine{}, fmt.Errorf("add paragraphs %d to %d: %w", next+1, end, written)
		}
		observed = observed.Add(time.Second)
		version, err := r.editingRoom.AppendUpdatesWithCredit(ctx, document.ID, []docs.BrowserUpdate{{
			Update: crdt.EncodeStateAsUpdateV1(editor, before), ContentChanged: true, Observed: observed,
		}})
		if err != nil {
			return editingRoomLine{}, fmt.Errorf("store the editing-room update of paragraphs %d to %d: %w", next+1, end, err)
		}
		if grown.Updates == 0 {
			grown.FirstVersion = int64(version)
		}
		grown.Updates++
		grown.LastVersion = int64(version)
	}
	return grown, nil
}

// readGrownDocument reads document's stored state back as the service decodes it
// (PgVersioned.LoadDocument) and fills line from it: the blocks its tree holds, the structs ygo
// decoded it into (Doc.StructCount, which is the struct count of its state's update, since a
// decoded state parks nothing), and its rendering's bytes and weight. It refuses a stored state
// whose rendering is not the document's markdown, whose blocks are not the plan's, any block of
// which lacks an id, or whose rendering a new document could hold, which would be no grown
// document.
func (r *seedRun) readGrownDocument(ctx context.Context, document documentPlan, line *documentLine) error {
	loaded, err := r.editingRoom.LoadDocument(ctx, document.ID)
	if err != nil {
		return err
	}
	if loaded.Doc == nil {
		return errors.New("its stored history holds no update")
	}
	tree, err := pmdoc.Read(loaded.Doc.GetXmlFragment(liveFragment))
	if err != nil {
		return err
	}
	rendering, err := pmdoc.Render(tree)
	if err != nil {
		return err
	}
	line.Blocks, line.StructCount, line.RenderingBytes = len(tree.Children), loaded.Doc.StructCount(), len(rendering)
	size := pmdoc.MeasureDocument(rendering)
	if size.Counted {
		line.RenderingElements = size.Elements
	} else {
		line.RenderingElements = fmt.Sprintf("more than %d", pmdoc.MaxDocumentElements)
	}
	live := document.LiveSpec
	switch {
	case rendering != live.Markdown:
		return fmt.Errorf("its stored state renders %d bytes, not the %d of its markdown", len(rendering), len(live.Markdown))
	case line.Blocks != live.Blocks:
		return fmt.Errorf("its stored state holds %d blocks, not the plan's %d", line.Blocks, live.Blocks)
	case pmdoc.BlockIDRepairCount(tree) != 0:
		return fmt.Errorf("its settlement left %d of its blocks with no id or a repeated one", pmdoc.BlockIDRepairCount(tree))
	case !size.TooLong() && !size.TooHeavy():
		return fmt.Errorf("its rendering of %d bytes and %v elements is one a new document could hold", line.RenderingBytes, line.RenderingElements)
	}
	return nil
}

// residentWatch is the seed process's peak resident memory over one step: where the kernel lets
// the process reset its peak (writing 5 to /proc/self/clear_refs, proc(5)), the peak it keeps from
// then (VmHWM); and otherwise, as under gVisor, which keeps no VmHWM, the most VmRSS read every
// residentSample, which can miss a peak shorter than that. Either way it is the step's own, not the
// process lifetime's.
type residentWatch struct {
	stop, done chan struct{}
	peak       int64
	hwm        bool
}

// watchResident starts a residentWatch, or answers why the seed cannot read its resident memory.
func watchResident() (*residentWatch, error) {
	rss, _, err := readResident()
	if err != nil {
		return nil, err
	}
	watch := &residentWatch{stop: make(chan struct{}), done: make(chan struct{}), peak: rss}
	if os.WriteFile("/proc/self/clear_refs", []byte("5"), 0) == nil {
		if _, hwm, err := readResident(); err == nil && hwm > 0 {
			watch.hwm = true
		}
	}
	go func() {
		defer close(watch.done)
		ticker := time.NewTicker(residentSample)
		defer ticker.Stop()
		for {
			select {
			case <-watch.stop:
				return
			case <-ticker.C:
				if rss, _, err := readResident(); err == nil {
					watch.peak = max(watch.peak, rss)
				}
			}
		}
	}()
	return watch, nil
}

// end stops the watch and answers the step's peak resident bytes and how they were read.
func (w *residentWatch) end() (int64, string) {
	close(w.stop)
	<-w.done
	rss, hwm, err := readResident()
	if err == nil {
		w.peak = max(w.peak, rss)
	}
	if w.hwm && err == nil {
		return max(w.peak, hwm), "VmHWM of /proc/self/status, reset at the step's start through /proc/self/clear_refs"
	}
	return w.peak, fmt.Sprintf("the most VmRSS of /proc/self/status read every %s through the step", residentSample)
}

// readResident is the process's resident bytes now (VmRSS) and its peak resident bytes (VmHWM, 0
// where the kernel keeps none), read from /proc/self/status.
func readResident() (rss, hwm int64, err error) {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, 0, err
	}
	found := false
	scanner := bufio.NewScanner(bytes.NewReader(status))
	for scanner.Scan() {
		name, value, ok := strings.Cut(scanner.Text(), ":")
		if !ok || (name != "VmRSS" && name != "VmHWM") {
			continue
		}
		kib, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(value), "kB")), 10, 64)
		if err != nil {
			return 0, 0, fmt.Errorf("read %s of /proc/self/status: %w", name, err)
		}
		if name == "VmRSS" {
			rss, found = kib<<10, true
		} else {
			hwm = kib << 10
		}
	}
	if !found {
		return 0, 0, errors.New("/proc/self/status holds no VmRSS")
	}
	return rss, hwm, nil
}
