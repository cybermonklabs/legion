package documents

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

const (
	changeChanged = "changed"
	changeAdded   = "added"
	changeRemoved = "removed"
	changeMoved   = "moved"
)

const (
	placeBeforeFirstSection = "before_first_section"
	placeAfterSection       = "after_section"
)

type artifactChanges struct {
	ArtifactID   string                  `json:"artifact_id"`
	From         int                     `json:"from"`
	To           int                     `json:"to"`
	DecisionOnly bool                    `json:"decision_only"`
	Unchanged    bool                    `json:"unchanged"`
	Sections     []artifactSectionChange `json:"sections"`
	Blocks       []artifactBlockChange   `json:"blocks"`
}

type artifactSectionChange struct {
	Heading         string  `json:"heading"`
	Occurrence      int     `json:"occurrence"`
	Change          string  `json:"change" enum:"changed,added,removed,moved"`
	Place           string  `json:"place,omitempty" enum:"before_first_section,after_section"`
	AfterHeading    *string `json:"after_heading,omitempty"`
	AfterOccurrence *int    `json:"after_occurrence,omitempty"`
}

type artifactBlockChange struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Change string `json:"change" enum:"changed,added,removed"`
}

func (s *Server) getArtifactChanges(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.changedDocument(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	from, fromValid := core.ParseVersionNumber(query.Get("from"))
	to, toValid := core.ParseVersionNumber(query.Get("to"))
	if !fromValid || !toValid {
		core.WriteError(w, r, apicode.InvalidVersion, fmt.Sprintf("from and to must be version numbers from 1 to %d", core.MaxIntegerColumn))
		return
	}
	if from >= to {
		core.WriteError(w, r, apicode.InvalidVersion, fmt.Sprintf("from (%d) must be below to (%d)", from, to))
		return
	}
	s.writeArtifactChanges(w, r, artifact.ID, from, to)
}

func (s *Server) changedDocument(w http.ResponseWriter, r *http.Request) (model.Artifact, bool) {
	artifact, err := core.LoadLiveArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return model.Artifact{}, false
	}
	return artifact, true
}

func (s *Server) writeArtifactChanges(w http.ResponseWriter, r *http.Request, artifactID string, from, to int) {
	before, after, err := s.twoVersions(r.Context(), artifactID, from, to)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	changes, err := compareVersions(before, after, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	changes.ArtifactID, changes.From, changes.To = artifactID, from, to
	core.WriteJSON(w, http.StatusOK, changes)
}

func (s *Server) twoVersions(ctx context.Context, artifactID string, from, to int) (versions.Stored, versions.Stored, error) {
	stored, err := versions.Texts(ctx, s.Deps.Store.Pool, artifactID, []int{from, to})
	if err != nil {
		return versions.Stored{}, versions.Stored{}, err
	}
	for _, number := range []int{from, to} {
		if _, held := stored[number]; !held {
			return versions.Stored{}, versions.Stored{}, core.Errorf(apicode.NotFound, "the document has no version %d", number)
		}
	}
	for _, number := range []int{from, to} {
		if !stored[number].File {
			continue
		}
		holdsBytes, err := s.versionHoldsBytes(ctx, artifactID, number)
		if err != nil {
			return versions.Stored{}, versions.Stored{}, err
		}
		if holdsBytes {
			return versions.Stored{}, versions.Stored{}, core.Errorf(apicode.NotDocument, "version %d of the document stores a file, not Markdown, so no change set compares it", number)
		}
		return versions.Stored{}, versions.Stored{}, s.BytelessVersionRefusal(artifactID, number, nil)
	}
	return stored[from], stored[to], nil
}

type cutVersion struct {
	text   string
	units  []cutUnit
	blocks []cutBlock
}

type cutUnit struct {
	key   placeKey
	text  string
	after sectionKey
}

func (unit cutUnit) isRun() bool {
	return unit.key.section == sectionKey{}
}

func (unit cutUnit) named(change string) artifactSectionChange {
	if !unit.isRun() {
		return artifactSectionChange{Heading: unit.key.section.heading, Occurrence: unit.key.section.occurrence, Change: change}
	}
	named := artifactSectionChange{Change: change, Place: placeBeforeFirstSection}
	if unit.after != (sectionKey{}) {
		heading, occurrence := unit.after.heading, unit.after.occurrence
		named.Place, named.AfterHeading, named.AfterOccurrence = placeAfterSection, &heading, &occurrence
	}
	return named
}

type placeKey struct {
	section    sectionKey
	run        string
	placed     bool
	at         sectionKey
	occurrence int
}

type sectionKey struct {
	heading    string
	occurrence int
}

type cutBlock struct {
	id   string
	node *pmdoc.Node
}

func compareVersions(before, after versions.Stored, reads func(bytes int)) (artifactChanges, error) {
	changes := artifactChanges{Sections: []artifactSectionChange{}, Blocks: []artifactBlockChange{}}
	if before.Text != after.Text {
		read, _, err := pmdoc.UnderOneSchema(func(pmdoc.Schema) ([2]cutVersion, error) {
			earlier, err := readCutVersion(before, reads)
			if err != nil {
				return [2]cutVersion{}, err
			}
			later, err := readCutVersion(after, reads)
			return [2]cutVersion{earlier, later}, err
		})
		if err != nil {
			return artifactChanges{}, err
		}
		earlier, later := read[0], read[1]
		if earlier.text == later.text {
			changes.DecisionOnly = true
		} else {
			nameChanges(&changes, earlier, later)
		}
	}
	changes.Unchanged = !changes.DecisionOnly && len(changes.Sections) == 0 && len(changes.Blocks) == 0
	return changes, nil
}

func nameChanges(changes *artifactChanges, earlier, later cutVersion) {
	keyRuns(earlier.units, later.units)
	paired := runsPairedByPlace(earlier.units, later.units)
	changesByKey(earlier.units, later.units,
		func(unit cutUnit) placeKey {
			if partner, held := paired[unit.key]; held {
				return partner
			}
			return unit.key
		},
		func(a, b cutUnit) bool { return a.text == b.text },
		movedUnits(earlier.units, later.units),
		func(unit cutUnit, change string) {
			changes.Sections = append(changes.Sections, unit.named(change))
		})
	changesByKey(earlier.blocks, later.blocks,
		func(block cutBlock) string { return block.id },
		func(a, b cutBlock) bool { return a.node.Equal(b.node) },
		nil,
		func(block cutBlock, change string) {
			changes.Blocks = append(changes.Blocks, artifactBlockChange{ID: block.id, Type: block.node.Type, Change: change})
		})
}

func keyRuns(earlier, later []cutUnit) {
	type spot struct {
		text  string
		after sectionKey
	}
	inEarlier := map[spot]struct{}{}
	for _, unit := range earlier {
		if unit.isRun() {
			inEarlier[spot{unit.text, unit.after}] = struct{}{}
		}
	}
	inBoth := map[spot]struct{}{}
	for _, unit := range later {
		if _, held := inEarlier[spot{unit.text, unit.after}]; unit.isRun() && held {
			inBoth[spot{unit.text, unit.after}] = struct{}{}
		}
	}
	for _, units := range [][]cutUnit{earlier, later} {
		left := map[string]int{}
		for index := range units {
			unit := &units[index]
			if !unit.isRun() {
				continue
			}
			if _, held := inBoth[spot{unit.text, unit.after}]; held {
				unit.key = placeKey{run: unit.text, placed: true, at: unit.after}
				continue
			}
			unit.key = placeKey{run: unit.text, occurrence: left[unit.text]}
			left[unit.text]++
		}
	}
}

func readCutVersion(stored versions.Stored, reads func(bytes int)) (cutVersion, error) {
	tree, err := docs.ReadStoredVersion(stored)
	if err != nil {
		return cutVersion{}, err
	}
	cut := docs.WithoutAskBlocks(tree)
	text, offsets, err := pmdoc.RenderWithBlockOffsets(cut)
	if err != nil {
		return cutVersion{}, err
	}
	return cutVersion{text: text, units: cutUnits(cut, text, offsets), blocks: cutTypedBlocks(cut, stored.Text, reads)}, nil
}

func cutUnits(doc *pmdoc.Node, text string, offsets []pmdoc.BlockOffset) []cutUnit {
	headings := map[string]*pmdoc.Node{}
	for _, child := range doc.Children {
		if child.Type == "heading" {
			headings[child.ID()] = child
		}
	}
	var units []cutUnit
	seen := map[string]int{"": 1}
	var key, last sectionKey
	start, free := -1, 0
	keepOutside := func(end int) {
		if run := strings.TrimRight(text[free:end], "\n"); run != "" {
			units = append(units, cutUnit{key: placeKey{run: run}, text: run, after: last})
		}
	}
	closeAt := func(end int) {
		if start >= 0 {
			units = append(units, cutUnit{key: placeKey{section: key}, text: strings.TrimRight(text[start:end], "\n")})
			start, free, last = -1, end, key
		}
	}
	for _, offset := range offsets {
		node, top := headings[offset.ID]
		if !top {
			continue
		}
		heading, _ := node.Attrs.Core.(pmdoc.HeadingAttrs)
		level := pmdoc.IntOr(heading.Level, 0)
		if level < 1 || level > 2 {
			continue
		}
		closeAt(offset.From)
		if level == 2 {
			keepOutside(offset.From)
			heading := pmdoc.TextContent(node)
			key = sectionKey{heading: heading, occurrence: seen[heading]}
			seen[heading]++
			start = offset.From
		}
	}
	closeAt(len(text))
	keepOutside(len(text))
	return units
}

func cutTypedBlocks(doc *pmdoc.Node, stored string, reads func(bytes int)) []cutBlock {
	var written *writtenIDs
	var blocks []cutBlock
	pmdoc.Walk(doc, func(node *pmdoc.Node) bool {
		if !pmdoc.IsTypedBlock(node.Type) {
			return true
		}
		if written == nil {
			written = writtenIDsIn(stored, reads)
		}
		if id := node.ID(); written.names(id) {
			blocks = append(blocks, cutBlock{id: id, node: node})
		}
		return true
	})
	return blocks
}

type writtenIDs struct {
	shortcuts []string
	quoted    map[string]struct{}
	reads     func(bytes int)
}

func writtenIDsIn(stored string, reads func(bytes int)) *writtenIDs {
	written := &writtenIDs{quoted: map[string]struct{}{}, reads: reads}
	hash, value := -1, -1
	shortcut := func(end int) {
		if hash >= 0 && end > hash+1 {
			written.shortcuts = append(written.shortcuts, stored[hash+1:end])
		}
	}
	for at := 0; at < len(stored); at++ {
		next := strings.IndexAny(stored[at:], `#"`)
		if next < 0 {
			written.readOf(len(stored) - at)
			break
		}
		written.readOf(next + 1)
		at += next
		if stored[at] == '#' {
			shortcut(at)
			hash = at
			continue
		}
		if value >= 0 {
			written.readOf(at - value)
			written.quoted[stored[value:at]] = struct{}{}
			value = -1
		}
		written.readOf(min(at, len("id=")))
		if strings.HasSuffix(stored[:at], "id=") {
			value = at + 1
		}
	}
	shortcut(len(stored))
	slices.SortFunc(written.shortcuts, written.compareWritten)
	return written
}

func (written *writtenIDs) names(id string) bool {
	spelled := pmdoc.TypedBlockIDAttribute(id)
	if shortcut, ok := strings.CutPrefix(spelled, "#"); ok {
		at, _ := slices.BinarySearchFunc(written.shortcuts, shortcut, written.compareWritten)
		if at == len(written.shortcuts) {
			return false
		}
		written.readOf(len(shortcut))
		return strings.HasPrefix(written.shortcuts[at], shortcut)
	}
	quoted := strings.TrimSuffix(strings.TrimPrefix(spelled, `id="`), `"`)
	written.readOf(len(quoted))
	_, held := written.quoted[quoted]
	return held
}

func (written *writtenIDs) compareWritten(a, b string) int {
	written.readOf(min(len(a), len(b)))
	return strings.Compare(a, b)
}

func (written *writtenIDs) readOf(bytes int) {
	if written.reads != nil {
		written.reads(bytes)
	}
}

func movedUnits(earlier, later []cutUnit) map[placeKey]struct{} {
	place := make(map[placeKey]int, len(earlier))
	for index, unit := range earlier {
		place[unit.key] = index
	}
	var units []placeKey
	var places []int
	for _, unit := range later {
		if at, holds := place[unit.key]; holds {
			units = append(units, unit.key)
			places = append(places, at)
		}
	}
	longest := make([]int, len(places))
	var starts []int
	for i := len(places) - 1; i >= 0; i-- {
		n := sort.Search(len(starts), func(n int) bool { return starts[n] < places[i] })
		longest[i] = n + 1
		if n == len(starts) {
			starts = append(starts, places[i])
		} else {
			starts[n] = places[i]
		}
	}
	moved := map[placeKey]struct{}{}
	need, last := len(starts), -1
	for i, at := range places {
		if longest[i] == need && at > last {
			need, last = need-1, at
			continue
		}
		moved[units[i]] = struct{}{}
	}
	return moved
}

func runsPairedByPlace(earlier, later []cutUnit) map[placeKey]placeKey {
	keys := func(units []cutUnit) map[placeKey]struct{} {
		held := make(map[placeKey]struct{}, len(units))
		for _, unit := range units {
			held[unit.key] = struct{}{}
		}
		return held
	}
	earlierKeys, laterKeys := keys(earlier), keys(later)
	left := map[sectionKey]placeKey{}
	for _, unit := range later {
		if _, held := earlierKeys[unit.key]; unit.isRun() && !held {
			left[unit.after] = unit.key
		}
	}
	paired := map[placeKey]placeKey{}
	for _, unit := range earlier {
		if _, held := laterKeys[unit.key]; !unit.isRun() || held {
			continue
		}
		if partner, found := left[unit.after]; found {
			paired[unit.key] = partner
		}
	}
	return paired
}

func changesByKey[T any, K comparable](earlier, later []T, key func(T) K, same func(a, b T) bool, moved map[K]struct{}, report func(item T, change string)) {
	held := make(map[K]T, len(earlier))
	for _, item := range earlier {
		held[key(item)] = item
	}
	kept := make(map[K]struct{}, len(later))
	for _, item := range later {
		name := key(item)
		kept[name] = struct{}{}
		before, holds := held[name]
		_, elsewhere := moved[name]
		switch {
		case !holds:
			report(item, changeAdded)
		case !same(before, item):
			report(item, changeChanged)
		case elsewhere:
			report(item, changeMoved)
		}
	}
	for _, item := range earlier {
		if _, holds := kept[key(item)]; !holds {
			report(item, changeRemoved)
		}
	}
}
