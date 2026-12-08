package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The pages of the tree read (issueTreeWalk): a comment page of the issue's comments, newest first,
// and within one comment page the node pages its walk is cut into, each within
// contracts.TreePageMaxBytes of JSON and the server's page size of nodes. Both cursors name the
// sources themselves rather than a cut of the store's log: a comment page by the positions of its
// comments (treeCommentPosition), a node page by the node it starts at.

// treeQuery is what one tree read reads, as parseIssueTreeQuery reads it off the request: the
// digest of its reader (treeReaderDigest), the position its comment page starts after, nil for
// the first comment page, and its cursor, nil for the first page of a comment page.
type treeQuery struct {
	reader string
	before *treeCommentPosition
	cursor *treeCursor
}

// parseIssueTreeQuery reads GET /api/v1/issues/{key}/tree's query for who, refusing 400
// INVALID_QUERY a key given twice, a comments_before of another shape, a cursor of another shape,
// one answered to another reader and one answered beside another comments_before.
func parseIssueTreeQuery(values url.Values, who model.Actor) (treeQuery, error) {
	asked := treeQuery{reader: treeReaderDigest(who)}
	for _, name := range []string{"cursor", "comments_before"} {
		if len(values[name]) > 1 {
			return treeQuery{}, errorf(apicode.InvalidQuery, "%s is given once", name)
		}
	}
	if values.Has("comments_before") {
		position, ok := parseTreeCommentPosition(values.Get("comments_before"))
		if !ok {
			return treeQuery{}, errorf(apicode.InvalidQuery,
				"comments_before must be <made_at>,<id>: the made_at (RFC 3339, in UTC, with microseconds) and the id of a comment, as the read that named it answers it")
		}
		asked.before = &position
	}
	if values.Has("cursor") {
		cursor, ok := parseTreeCursor(values.Get("cursor"))
		switch {
		case !ok:
			return treeQuery{}, errorf(apicode.InvalidQuery, "cursor is no cursor a page of the tree answered: read the first page again")
		case cursor.Reader != asked.reader:
			return treeQuery{}, errorf(apicode.InvalidQuery, "cursor was answered to another reader: read the first page again")
		case cursor.Before != asked.beforeText():
			return treeQuery{}, errorf(apicode.InvalidQuery,
				"cursor was answered beside comments_before %q and the request gives %q: send it back beside the comments_before its page was read with", cursor.Before, asked.beforeText())
		}
		asked.cursor = &cursor
	}
	return asked, nil
}

// beforeText is the comments_before the query gives, as a cursor names it: "" for none.
func (q treeQuery) beforeText() string {
	if q.before == nil {
		return ""
	}
	return q.before.String()
}

// treeReaderDigest binds a cursor to the credential used by the visibility predicate, including
// the author it proved. It stores a digest, not the credential.
func treeReaderDigest(who model.Actor) string {
	raw, err := json.Marshal(refs.VisibilityArg(who))
	if err != nil {
		panic("encode a tree reader: " + err.Error())
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// treeCommentPosition is a place in the order of an issue's comments: a comment's made_at and id.
// The comments older than it are those made before madeAt, and those made at madeAt whose id is
// lower.
type treeCommentPosition struct {
	madeAt time.Time
	id     string
}

// String is the position written `<made_at>,<id>`.
func (p treeCommentPosition) String() string {
	return (threadPosition{at: p.madeAt, id: p.id}).cursor()
}

// olderThan reports whether p comes before other in made_at and then id.
func (p treeCommentPosition) olderThan(other treeCommentPosition) bool {
	if order := p.madeAt.Compare(other.madeAt); order != 0 {
		return order < 0
	}
	return p.id < other.id
}

// parseTreeCommentPosition reads a position written as String writes it, and false for any other
// text: a made_at of another form, or an id that is no canonical uuid.
func parseTreeCommentPosition(written string) (treeCommentPosition, bool) {
	position, valid := parseThreadPosition(written)
	return treeCommentPosition{madeAt: position.at, id: position.id}, valid
}

// commentPosition is comment's place in the order of its issue's comments.
func commentPosition(comment model.Comment) treeCommentPosition {
	return treeCommentPosition{madeAt: comment.CreatedAt, id: comment.ID}
}

// treeCommentWindow is one comment page: its comments, the oldest and the newest of them (floor
// and ceiling, nil for a page of none), and next, the comments_before it answers, its floor where
// an older comment of the issue remains and nil where none does.
type treeCommentWindow struct {
	comments       []model.Comment
	floor, ceiling *treeCommentPosition
	next           *treeCommentPosition
}

// treeCommentWindowOf is the comment page asked reads of comments, the issue key's comments: the
// contracts.TreeCommentPageSize newest, older than its comments_before where it gives one; and
// beside a cursor the comments between the floor and the ceiling the cursor names, both included,
// so every node page of one comment page reads the comments its first page read. A comments_before
// that no comment of the issue is older than names no comment page and is refused 400
// INVALID_QUERY.
func treeCommentWindowOf(key string, comments []model.Comment, asked treeQuery) (treeCommentWindow, error) {
	var window treeCommentWindow
	if asked.cursor != nil {
		if asked.cursor.floor != nil {
			floor, ceiling := *asked.cursor.floor, *asked.cursor.ceiling
			for _, comment := range comments {
				position := commentPosition(comment)
				if !position.olderThan(floor) && !ceiling.olderThan(position) {
					window.comments = append(window.comments, comment)
				}
			}
			window.floor, window.ceiling = &floor, &ceiling
		}
	} else {
		newest := make([]model.Comment, 0, min(len(comments), contracts.TreeCommentPageSize))
		for index := len(comments) - 1; index >= 0 && len(newest) < contracts.TreeCommentPageSize; index-- {
			if asked.before != nil && !commentPosition(comments[index]).olderThan(*asked.before) {
				continue
			}
			newest = append(newest, comments[index])
		}
		if asked.before != nil && len(newest) == 0 {
			return treeCommentWindow{}, errorf(apicode.InvalidQuery,
				"comments_before %s names no comment page of %s: no comment of it is older", asked.before, key)
		}
		if len(newest) > 0 {
			ceiling, floor := commentPosition(newest[0]), commentPosition(newest[len(newest)-1])
			window.floor, window.ceiling = &floor, &ceiling
		}
		window.comments = newest
	}
	if window.floor != nil {
		for _, comment := range comments {
			if commentPosition(comment).olderThan(*window.floor) {
				next := *window.floor
				window.next = &next
				break
			}
		}
	}
	return window, nil
}

// treeCursor is what a cursor names: its reader (treeReaderDigest), the comments_before its pages
// are read beside, "" for the first comment page, the floor and the ceiling of that comment page
// (treeCommentWindow), both "" for a page of no comments, the node its page starts at, and the
// context nodes owed to the pages after it: each one the node a 413 refused would have brought,
// which the first later page whose node names it answers. It is written as JSON in URL base64 with
// no padding.
type treeCursor struct {
	Issue   string      `json:"p"`
	Source  string      `json:"s"`
	Reader  string      `json:"r"`
	Before  string      `json:"b,omitempty"`
	Floor   string      `json:"f,omitempty"`
	Ceiling string      `json:"c,omitempty"`
	Kind    string      `json:"k"`
	ID      string      `json:"i"`
	Owed    [][2]string `json:"o,omitempty"`

	floor, ceiling *treeCommentPosition
}

// encode is the cursor as a page answers it.
func (c treeCursor) encode() string {
	encoded, err := json.Marshal(c)
	if err != nil {
		// Every member is a string, and json.Marshal fails on none.
		panic("encode a tree cursor: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(encoded)
}

// parseTreeCursor reads a cursor encode wrote, and false for any other text.
func parseTreeCursor(written string) (treeCursor, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(written)
	if err != nil {
		return treeCursor{}, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var cursor treeCursor
	if err := decoder.Decode(&cursor); err != nil || decoder.More() || cursor.Reader == "" || cursor.Issue == "" || cursor.Source == "" || cursor.Kind == "" || cursor.ID == "" {
		return treeCursor{}, false
	}
	if cursor.Before != "" {
		if _, ok := parseTreeCommentPosition(cursor.Before); !ok {
			return treeCursor{}, false
		}
	}
	switch {
	case cursor.Floor == "" && cursor.Ceiling == "":
	case cursor.Floor == "" || cursor.Ceiling == "":
		return treeCursor{}, false
	default:
		floor, floorOK := parseTreeCommentPosition(cursor.Floor)
		ceiling, ceilingOK := parseTreeCommentPosition(cursor.Ceiling)
		if !floorOK || !ceilingOK || ceiling.olderThan(floor) {
			return treeCursor{}, false
		}
		cursor.floor, cursor.ceiling = &floor, &ceiling
	}
	for _, owed := range cursor.Owed {
		if owed[0] == "" || owed[1] == "" {
			return treeCursor{}, false
		}
	}
	return cursor, true
}

// issueTreeNodeTooLarge is the body of 413 TREE_NODE_TOO_LARGE: the node no page within the bound
// can hold, by its store kind and id, the bytes its JSON takes, the bound, and the cursor of the
// page after it, null where no node follows it.
type issueTreeNodeTooLarge struct {
	Code         string             `json:"code"`
	Error        string             `json:"error"`
	Node         model.IssueTreeEnd `json:"node"`
	EncodedBytes int                `json:"encoded_bytes"`
	Bound        int                `json:"bound"`
	Cursor       *string            `json:"cursor"`
}

// issueTreeNodeContextTooLarge is the body of 413 TREE_NODE_CONTEXT_TOO_LARGE: the node that, with
// the context nodes it brings, holds more nodes than the page's node bound, by its store kind and
// id, how many nodes it would hold, the bound in force, and the cursor of the page after it, null
// where no node follows it.
type issueTreeNodeContextTooLarge struct {
	Code      string             `json:"code"`
	Error     string             `json:"error"`
	Node      model.IssueTreeEnd `json:"node"`
	NodeCount int                `json:"node_count"`
	Bound     int                `json:"bound"`
	Cursor    *string            `json:"cursor"`
}

// treeDisplayChunk is how many nodes the first display-tree read of a page registers; each later
// read of the same page registers twice as many as the one before, so a page cut after a few
// nodes reads the trees of a few, and a page of many small nodes makes few reads.
const treeDisplayChunk = 64

// treeContextPlan is where a walk answers each of its context nodes, the same for every page of
// one comment page. A context is due at the first node that names it, as its parent or at a
// tuple's far end, or that brings a context whose own tuple names it, whichever comes first
// (due); last is the last node that names it itself. pointsTo is each context's tuples to other
// contexts, and pointedBy the same read backwards. A context arrives on the page of the node it
// is due at, so on the first page whose tuple names it; one a refused node would have brought is
// owed to the next page that names it or brings a context naming it.
type treeContextPlan struct {
	walk                *issueTreeWalk
	due, last           map[refs.Target]int
	pointsTo, pointedBy map[refs.Target][]refs.Target
	order               []refs.Target
	namedAt             map[refs.Target][]int
	nextDue, dueSuffix  []int
}

// newTreeContextPlan plans walk's context nodes.
func newTreeContextPlan(walk *issueTreeWalk) *treeContextPlan {
	plan := &treeContextPlan{
		walk: walk, due: map[refs.Target]int{}, last: map[refs.Target]int{},
		pointsTo: map[refs.Target][]refs.Target{}, pointedBy: map[refs.Target][]refs.Target{},
		order:   walk.contextOrder(),
		namedAt: map[refs.Target][]int{},
	}
	for index, names := range walk.names {
		for _, context := range names {
			plan.last[context] = index
			plan.namedAt[context] = append(plan.namedAt[context], index)
		}
	}
	for _, from := range plan.order {
		for _, tuple := range walk.contextTuples[from] {
			to := refs.Target{Kind: tuple.To.Kind, ID: tuple.To.ID}
			if _, context := walk.contexts[to]; !context || to == from || slices.Contains(plan.pointsTo[from], to) {
				continue
			}
			plan.pointsTo[from] = append(plan.pointsTo[from], to)
			plan.pointedBy[to] = append(plan.pointedBy[to], from)
		}
	}
	// Visit direct namings in walk order and follow each context's tuples before moving to the
	// next node. The first visit is its earliest due; each context is expanded once, cycles too.
	var pending []refs.Target
	for index, names := range walk.names {
		pending = pending[:0]
		for _, target := range names {
			if _, due := plan.due[target]; !due {
				plan.due[target] = index
				pending = append(pending, target)
			}
		}
		for at := 0; at < len(pending); at++ {
			for _, to := range plan.pointsTo[pending[at]] {
				if _, due := plan.due[to]; !due {
					plan.due[to] = index
					pending = append(pending, to)
				}
			}
		}
	}
	if len(plan.due) != 0 {
		plan.nextDue = make([]int, len(walk.nodes)+1)
		plan.dueSuffix = make([]int, len(walk.nodes)+1)
		plan.nextDue[len(walk.nodes)] = len(walk.nodes)
		for _, index := range plan.due {
			plan.dueSuffix[index]++
		}
		for index := len(walk.nodes) - 1; index >= 0; index-- {
			plan.nextDue[index] = plan.nextDue[index+1]
			if plan.dueSuffix[index] != 0 {
				plan.nextDue[index] = index
			}
			plan.dueSuffix[index] += plan.dueSuffix[index+1]
		}
	}
	return plan
}

// nextRelevant skips nodes that cannot deliver a new context. With nothing owed, only a new due
// can do so. With context owed, its next direct naming can too; a tuple naming it arrives either
// with a new due context or with another owed context, whose direct namings are checked here.
// Refusing a skipped node changes no context delivery, and every walk node is counted separately.
func (plan *treeContextPlan) nextRelevant(index int, owing [][2]string) int {
	next := len(plan.walk.nodes)
	if index >= next || len(plan.nextDue) == 0 {
		return next
	}
	next = plan.nextDue[index]
	for _, end := range owing {
		positions := plan.namedAt[refs.Target{Kind: end[0], ID: end[1]}]
		at, _ := slices.BinarySearch(positions, index)
		if at < len(positions) && positions[at] < next {
			next = positions[at]
		}
	}
	return next
}

// treePageCut is the state one page is cut with: the index of its first node, the context its
// cursor owes, and the context it has placed so far.
type treePageCut struct {
	plan   *treeContextPlan
	start  int
	owed   map[refs.Target]bool
	placed map[refs.Target]bool
}

// cut is the state of a page that starts at start beside a cursor that owes owing.
func (plan *treeContextPlan) cut(start int, owing [][2]string) *treePageCut {
	cut := &treePageCut{plan: plan, start: start, owed: make(map[refs.Target]bool, len(owing)), placed: map[refs.Target]bool{}}
	for _, end := range owing {
		cut.owed[refs.Target{Kind: end[0], ID: end[1]}] = true
	}
	return cut
}

// answered reports whether a page before cut's answered target, under the owed set owed: it is due
// before the page, and no cursor owes it.
func (cut *treePageCut) answered(target refs.Target, owed map[refs.Target]bool) bool {
	at, due := cut.plan.due[target]
	return due && at < cut.start && !owed[target]
}

// bring is the context the node at index brings onto cut's page: each context it names that no
// page has answered yet, then each such context their own tuples name, in that order.
func (cut *treePageCut) bring(index int) []refs.Target {
	var bringing []refs.Target
	pending := func(target refs.Target) bool {
		return !cut.answered(target, cut.owed) && !cut.placed[target] && !slices.Contains(bringing, target)
	}
	for _, target := range cut.plan.walk.names[index] {
		if pending(target) {
			bringing = append(bringing, target)
		}
	}
	for at := 0; at < len(bringing); at++ {
		for _, far := range cut.plan.pointsTo[bringing[at]] {
			if pending(far) {
				bringing = append(bringing, far)
			}
		}
	}
	return bringing
}

// reachable reports whether a page from index after on answers target, a context owed under owed,
// once the node before after has brought bringing: a node from there on names it, or a context
// still to come holds a tuple to it, one due from there on or one owed that is itself reachable.
func (cut *treePageCut) reachable(target refs.Target, after int, owed map[refs.Target]bool, bringing []refs.Target) bool {
	seen := map[refs.Target]bool{}
	var reach func(target refs.Target) bool
	reach = func(target refs.Target) bool {
		if at, named := cut.plan.last[target]; named && at >= after {
			return true
		}
		if seen[target] {
			return false
		}
		seen[target] = true
		for _, from := range cut.plan.pointedBy[target] {
			switch _, due := cut.plan.due[from]; {
			case cut.placed[from] || slices.Contains(bringing, from) || cut.answered(from, owed):
				// Answered already, beside its tuples.
			case owed[from]:
				if reach(from) {
					return true
				}
			case due:
				// Due from after on: every context due before it on this page is placed.
				return true
			}
		}
		return false
	}
	return reach(target)
}

// owing is the owed context, under owed, a cursor at index after carries once the node before it
// has brought bringing: each one no page has answered that a page from after on answers.
func (cut *treePageCut) owing(after int, bringing []refs.Target, owed map[refs.Target]bool) [][2]string {
	if len(owed) == 0 {
		return nil
	}
	var list [][2]string
	for _, target := range cut.plan.order {
		if owed[target] && !cut.placed[target] && !slices.Contains(bringing, target) && cut.reachable(target, after, owed, bringing) {
			list = append(list, [2]string{target.Kind, target.ID})
		}
	}
	return list
}

// refusedOwed is the owed set after cut's page refuses its node at offset 0, which would have
// brought bringing: what the cursor owed, and what the node would have brought.
func (cut *treePageCut) refusedOwed(bringing []refs.Target) map[refs.Target]bool {
	owed := make(map[refs.Target]bool, len(cut.owed)+len(bringing))
	for target := range cut.owed {
		if !cut.placed[target] {
			owed[target] = true
		}
	}
	for _, target := range bringing {
		owed[target] = true
	}
	return owed
}

// treePageCost is what one node adds to a page beside the nodes before it on that page: its bytes
// with its tuples, the context it brings and their tuples (add), how many nodes that is (taking),
// how many tuples (tuples), the context it brings (bringing), and the envelope of a page that
// ends after it (shell, envelope bytes).
type treePageCost struct {
	size, add, taking, tuples int
	bringing                  []refs.Target
	shell                     model.IssueTreeRead
	envelope                  int
}

// treeTailKey identifies one continuation. Before index, every context due there has been
// delivered except those named by owing, the same ordered JSON list the cursor carries.
type treeTailKey struct {
	index int
	owing string
}

func treeTailKeyOf(index int, owing [][2]string) treeTailKey {
	key := treeTailKey{index: index}
	if len(owing) != 0 {
		encoded, err := json.Marshal(owing)
		if err != nil {
			panic("encode tree continuation: " + err.Error())
		}
		key.owing = string(encoded)
	}
	return key
}

type treeTailPhase uint8

const (
	tailEnter treeTailPhase = iota
	tailAccepted
	tailRefused
	tailAmbiguous
)

// treeTailFrame evaluates one continuation without recursing on the Go stack. accepted is the
// cursor state if this node delivers its context; refused is the state if it does not.
type treeTailFrame struct {
	key      treeTailKey
	next     treeTailKey
	page     *treePageCut
	owing    [][2]string
	cost     treePageCost
	accepted [][2]string
	refused  [][2]string
	phase    treeTailPhase
}

// writeIssueTreePage answers the page of walk asked names: from its cursor's node on, or from the
// walk's first node, as many nodes as fit both maxNodes, context included, and
// contracts.TreePageMaxBytes of JSON, its body's newline included. Each context node stands on the
// page of the node it is due at (treeContextPlan), after the page's tree nodes, with its own
// tuples; one whose node a 413 refused is owed to a later page, which the refusal's cursor
// carries. A page whose first node cannot stand alone is refused: 413 TREE_NODE_TOO_LARGE where it
// passes the byte bound, 413 TREE_NODE_CONTEXT_TOO_LARGE where it and the context it brings pass
// the node bound. A page that holds nodes ends before a node that does not fit beside them, in
// bytes or nodes, and its cursor names it. Its remaining counts every later walk node, refused
// ones included, and every context the complete continuation delivers.
func (s *server) writeIssueTreePage(w http.ResponseWriter, r *http.Request, walk *issueTreeWalk, asked treeQuery, maxNodes int) {
	// A test recorder can observe pure planner work, which response bytes cannot measure.
	// The production HTTP writer does not implement this private interface.
	var observe func(int, int)
	if recorder, ok := w.(interface{ treePlannerWork(int, int) }); ok {
		observe = recorder.treePlannerWork
	}
	source, err := treeSourceDigest(walk)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if asked.cursor != nil && asked.cursor.Source != source {
		writeError(w, r, apicode.InvalidQuery, "cursor's legacy sources changed: read the first page again")
		return
	}
	start := 0
	var owing [][2]string
	if asked.cursor != nil {
		start = walk.indexOf(refs.Target{Kind: asked.cursor.Kind, ID: asked.cursor.ID})
		if start < 0 {
			writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("cursor names no node of the tree of %s: read the first page again", walk.key))
			return
		}
		owing = asked.cursor.Owed
	}
	plan := newTreeContextPlan(walk)
	cut := plan.cut(start, owing)
	nodes := walk.nodes[start:min(len(walk.nodes), start+maxNodes)]
	contexts := map[refs.Target]*model.IssueTreeNode{}
	wants := wantsDisplayTrees(r)
	prepared := make([]bool, len(walk.nodes))
	// Current-page rendering and continuation lookahead share one batched display-tree reader.
	prepareMany := func(indexes []int) {
		if len(indexes) == 0 {
			return
		}
		trees, built := s.readDisplayTrees(r.Context(), wants), builtDisplayTrees(wants)
		var prepareContext func(target refs.Target)
		prepareContext = func(target refs.Target) {
			if contexts[target] != nil || cut.answered(target, cut.owed) {
				return
			}
			context := walk.contexts[target]
			contexts[target] = &context
			built.textIn(treeTextMode(context.Kind), &context.TextTree, context.Text)
			for _, far := range plan.pointsTo[target] {
				prepareContext(far)
			}
		}
		for _, at := range indexes {
			if prepared[at] {
				continue
			}
			node := &walk.nodes[at]
			registerTreeNodeText(trees, node, walk.sources[refs.Target{Kind: node.Kind, ID: node.ID}])
			for _, target := range walk.names[at] {
				prepareContext(target)
			}
			prepared[at] = true
		}
		trees.resolve()
		built.resolve()
	}
	var prefetchable func(int) (bool, bool)
	prepare := func(index, batch int) bool {
		if prepared[index] {
			return true
		}
		if !wants {
			prepareMany([]int{index})
			return true
		}
		indexes := make([]int, 0, min(batch, len(walk.nodes)-index))
		for at := index; at < min(len(walk.nodes), index+batch); at++ {
			if prepared[at] {
				continue
			}
			if at != index {
				fits, ok := prefetchable(at)
				if !ok {
					return false
				}
				if !fits {
					continue
				}
			}
			indexes = append(indexes, at)
		}
		prepareMany(indexes)
		return true
	}
	read := model.IssueTreeRead{
		Issue: walk.key, Documents: &walk.documents,
		Nodes: []model.IssueTreeNode{}, DocumentNodes: []model.IssueTreeDocumentNode{}, Tuples: []model.IssueTreeTuple{},
	}
	if walk.first && asked.cursor == nil {
		read.DocumentNodes = walk.listed
	}
	if walk.window.next != nil {
		next := walk.window.next.String()
		read.CommentsBefore = &next
	}
	cursorAt := func(index int, owing [][2]string) *string {
		if index >= len(walk.nodes) {
			return nil
		}
		cursor := treeCursor{Issue: walk.key, Source: source, Reader: asked.reader, Before: asked.beforeText(), Kind: walk.nodes[index].Kind, ID: walk.nodes[index].ID, Owed: owing}
		if walk.window.floor != nil {
			cursor.Floor, cursor.Ceiling = walk.window.floor.String(), walk.window.ceiling.String()
		}
		encoded := cursor.encode()
		return &encoded
	}
	sizeOf := func(value any) (int, bool) {
		size, err := encodedLength(value)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return 0, false
		}
		return size, true
	}
	tuplesSize := func(tuples []model.IssueTreeTuple, held int) (int, bool) {
		total := 0
		for index := range tuples {
			size, ok := sizeOf(&tuples[index])
			if !ok {
				return 0, false
			}
			total += size + treeComma(held+index)
		}
		return total, true
	}
	// Cache each encoded node and tuple payload once, even when several continuation states
	// reach it with different owed contexts. The second element includes the tuple commas
	// within its own group, but not a comma before that group.
	nodeBytes := make([][2]int, len(walk.nodes))
	contextBytes := map[refs.Target][2]int{}
	plainNodes := map[int][2]int{}
	plainContexts := map[refs.Target][2]int{}
	encoded := func(node *model.IssueTreeNode, tuples []model.IssueTreeTuple, omitTrees bool) ([2]int, bool) {
		if omitTrees {
			plain := *node
			plain.TextTree = nil
			if node.Decision != nil {
				decision := *node.Decision
				decision.TextTree = nil
				plain.Decision = &decision
			}
			if node.Ask != nil {
				ask := *node.Ask
				ask.AnswerTree = nil
				plain.Ask = &ask
			}
			node = &plain
		}
		size, ok := sizeOf(node)
		if !ok {
			return [2]int{}, false
		}
		tupleBytes, ok := tuplesSize(tuples, 0)
		return [2]int{size, tupleBytes}, ok
	}
	groupBytes := func(size, count, held int) int {
		if count > 0 && held > 0 {
			size += len(",")
		}
		return size
	}
	payloadCost := func(index, count, held int, bringing []refs.Target, plain bool) (treePageCost, bool) {
		cost := treePageCost{taking: 1, tuples: len(walk.tuples[index]), bringing: bringing}
		var ok bool
		plainNode := plain && wants && !prepared[index]
		size := nodeBytes[index]
		if plainNode {
			size = plainNodes[index]
		}
		if size[0] == 0 {
			if size, ok = encoded(&walk.nodes[index], walk.tuples[index], plainNode); !ok {
				return cost, false
			}
			if plainNode {
				plainNodes[index] = size
			} else {
				nodeBytes[index] = size
			}
		}
		cost.size = size[0]
		cost.add = size[0] + treeComma(count) + groupBytes(size[1], cost.tuples, held)
		for _, target := range bringing {
			context := contexts[target]
			plainContext := plain && wants && context == nil
			size := contextBytes[target]
			if plainContext {
				size = plainContexts[target]
			}
			if size[0] == 0 {
				if context == nil {
					node := walk.contexts[target]
					context = &node
				}
				if size, ok = encoded(context, walk.contextTuples[target], plainContext); !ok {
					return cost, false
				}
				if plainContext {
					plainContexts[target] = size
				} else {
					contextBytes[target] = size
				}
			}
			own := len(walk.contextTuples[target])
			cost.add += size[0] + treeComma(count+cost.taking) + groupBytes(size[1], own, held+cost.tuples)
			cost.taking++
			cost.tuples += own
		}
		return cost, true
	}
	envelope := func(after int, owing [][2]string, futureContexts int, base model.IssueTreeRead) (model.IssueTreeRead, int, bool) {
		shell := base
		shell.Nodes, shell.Tuples = []model.IssueTreeNode{}, []model.IssueTreeTuple{}
		shell.Cursor = cursorAt(after, owing)
		shell.Remaining = nil
		if after < len(walk.nodes) {
			remaining := len(walk.nodes) - after + futureContexts
			shell.Remaining = &remaining
		}
		size, ok := sizeOf(shell)
		return shell, size, ok
	}
	fits := func(payload int, cost treePageCost) bool {
		return payload+cost.add+cost.envelope+len("\n") <= contracts.TreePageMaxBytes
	}

	// Ordinary page breaks only retry a node alone; only standalone refusals change which
	// contexts arrive. Count that delivery over the full continuation, keyed by next relevant
	// node and owed contexts. Ordinary nodes are counted by their index span, not stack frames.
	//
	// Before visiting a child, bound its envelope with zero future contexts and with every
	// still-potential context. Only Remaining's decimal width can differ. A lower-envelope
	// refusal visits only the refused child; an upper-envelope fit only the accepted child.
	// Only a real width-boundary ambiguity needs the accepted child's exact count to decide.
	continuationBase := read
	continuationBase.DocumentNodes = []model.IssueTreeDocumentNode{}
	// Assume every context due before a future node was delivered. This minimizes the context
	// it must bring in any continuation; an empty owed cursor minimizes the envelope too.
	// It is safe to omit a prefetch only when even that lower bound cannot fit.
	minimumFits := map[int]bool{}
	prefetchable = func(index int) (bool, bool) {
		if fits, held := minimumFits[index]; held {
			return fits, true
		}
		bringing := plan.cut(index, nil).bring(index)
		if len(bringing)+1 > maxNodes {
			minimumFits[index] = false
			return false, true
		}
		minimum, ok := payloadCost(index, 0, 0, bringing, true)
		if !ok {
			return false, false
		}
		_, minimum.envelope, ok = envelope(index+1, nil, 0, continuationBase)
		if !ok {
			return false, false
		}
		fit := fits(0, minimum)
		minimumFits[index] = fit
		return fit, true
	}
	// Bounds are only for decisions. Every response still uses the exact continuation count.
	// Removing optional display-tree fields gives a payload lower bound without any tree read.
	prepareTail := func(index int, owing [][2]string) bool {
		indexes := make([]int, 0, treeDisplayChunk)
		for at, seen := index, 0; at < len(walk.nodes) && seen < treeDisplayChunk; seen++ {
			if !prepared[at] {
				fit, ok := prefetchable(at)
				if !ok {
					return false
				}
				if fit {
					indexes = append(indexes, at)
				}
			}
			at = plan.nextRelevant(at+1, owing)
		}
		prepareMany(indexes)
		return true
	}
	keyOf := func(index int, owing [][2]string) treeTailKey {
		index = plan.nextRelevant(index, owing)
		if index == len(walk.nodes) {
			return treeTailKey{index: index}
		}
		return treeTailKeyOf(index, owing)
	}
	contextCounts := map[treeTailKey]int{}
	visitedStates := 0
	contextCount := func(index int, owing [][2]string) (int, bool) {
		key := keyOf(index, owing)
		if key.index == len(walk.nodes) {
			return 0, true
		}
		if count, held := contextCounts[key]; held {
			return count, true
		}
		stack := []treeTailFrame{{key: key, page: plan.cut(key.index, owing), owing: owing}}
		refuse := func(frame *treeTailFrame) {
			frame.phase = tailRefused
			frame.refused = frame.page.owing(frame.key.index+1, nil, frame.page.refusedOwed(frame.cost.bringing))
			frame.next = keyOf(frame.key.index+1, frame.refused)
		}
		for len(stack) != 0 {
			frame := &stack[len(stack)-1]
			at := frame.key.index
			if frame.phase == tailEnter {
				if observe != nil {
					visitedStates++
					observe(visitedStates, len(stack))
				}
				frame.cost.bringing = frame.page.bring(at)
				frame.accepted = frame.page.owing(at+1, frame.cost.bringing, frame.page.owed)
				frame.next = keyOf(at+1, frame.accepted)
				frame.phase = tailAccepted
				if len(frame.cost.bringing)+1 > maxNodes {
					refuse(frame)
					continue
				}
				if len(frame.cost.bringing) != 0 {
					cost, ok := payloadCost(at, 0, 0, frame.cost.bringing, true)
					if !ok {
						return 0, false
					}
					_, lower, ok := envelope(at+1, frame.accepted, 0, continuationBase)
					if !ok {
						return 0, false
					}
					cost.envelope = lower
					frame.cost = cost
					if !fits(0, cost) {
						refuse(frame)
						continue
					}
					if wants && !prepared[at] {
						if !prepareTail(at, frame.owing) {
							return 0, false
						}
						cost, ok = payloadCost(at, 0, 0, frame.cost.bringing, false)
						if !ok {
							return 0, false
						}
						cost.envelope = lower
						frame.cost = cost
					}
					if !fits(0, cost) {
						refuse(frame)
						continue
					}
					// Every undelivered context is either due from at+1 on or carried by
					// this accepted cursor. Refusals can only remove some deliveries.
					possible := len(frame.accepted)
					if len(plan.dueSuffix) != 0 {
						possible += plan.dueSuffix[at+1]
					}
					_, upper, ok := envelope(at+1, frame.accepted, possible, continuationBase)
					if !ok {
						return 0, false
					}
					cost.envelope = upper
					if !fits(0, cost) {
						frame.phase = tailAmbiguous
					}
				}
			}
			count, held := contextCounts[frame.next]
			if !held {
				if frame.next.index == len(walk.nodes) {
					contextCounts[frame.next] = 0
					continue
				}
				owing := frame.accepted
				if frame.phase == tailRefused {
					owing = frame.refused
				}
				stack = append(stack, treeTailFrame{key: frame.next, page: plan.cut(frame.next.index, owing), owing: owing})
				continue
			}
			if frame.phase == tailAmbiguous {
				_, size, ok := envelope(at+1, frame.accepted, count, continuationBase)
				if !ok {
					return 0, false
				}
				frame.cost.envelope = size
				if !fits(0, frame.cost) {
					refuse(frame)
					continue
				}
			}
			if frame.phase != tailRefused {
				count += len(frame.cost.bringing)
			}
			contextCounts[frame.key] = count
			stack = stack[:len(stack)-1]
		}
		return contextCounts[key], true
	}
	measure := func(page *treePageCut, index, count, held int, base model.IssueTreeRead) (treePageCost, bool) {
		cost, ok := payloadCost(index, count, held, page.bring(index), false)
		if !ok {
			return cost, false
		}
		owing := page.owing(index+1, cost.bringing, page.owed)
		futureContexts, ok := contextCount(index+1, owing)
		if !ok {
			return cost, false
		}
		cost.shell, cost.envelope, ok = envelope(index+1, owing, futureContexts, base)
		return cost, ok
	}
	var brought []refs.Target
	payload, count, held, chunk := 0, 0, 0, treeDisplayChunk
	for offset := range nodes {
		index, node := start+offset, &nodes[offset]
		if offset > 0 {
			bringing := cut.bring(index)
			minimum, ok := payloadCost(index, count, held, bringing, true)
			if !ok {
				return
			}
			_, minimum.envelope, ok = envelope(index+1, cut.owing(index+1, bringing, cut.owed), 0, read)
			if !ok {
				return
			}
			// A node not returned by this page needs no display-tree read when its plain
			// payload and smallest envelope already force the same cut.
			if count+minimum.taking > maxNodes || !fits(payload, minimum) {
				break
			}
		}
		if !prepared[index] {
			if !prepare(index, chunk) {
				return
			}
			chunk *= 2
		}
		cost, ok := measure(cut, index, count, held, read)
		if !ok {
			return
		}
		if offset > 0 && (!fits(payload, cost) || count+cost.taking > maxNodes) {
			break
		}
		if !fits(payload, cost) || cost.taking > maxNodes {
			refused := cursorAt(index+1, cut.owing(index+1, nil, cut.refusedOwed(cost.bringing)))
			if !fits(payload, cost) {
				code, status := refusalPair(r, apicode.TreeNodeTooLarge)
				WriteJSON(w, status, issueTreeNodeTooLarge{
					Code: code, Error: fmt.Sprintf("the %s %s cannot fit with its required context in a tree page bounded to %d bytes; read on from cursor or read the document whole", node.Kind, node.ID, contracts.TreePageMaxBytes),
					Node:         model.IssueTreeEnd{Kind: node.Kind, ID: node.ID},
					EncodedBytes: cost.size, Bound: contracts.TreePageMaxBytes, Cursor: refused,
				})
				return
			}
			code, status := refusalPair(r, apicode.TreeNodeContextTooLarge)
			WriteJSON(w, status, issueTreeNodeContextTooLarge{
				Code: code, Error: fmt.Sprintf("the %s %s and the context nodes it brings are %d nodes, past a tree page's bound of %d nodes; read on from cursor", node.Kind, node.ID, cost.taking, maxNodes),
				Node:      model.IssueTreeEnd{Kind: node.Kind, ID: node.ID},
				NodeCount: cost.taking, Bound: maxNodes, Cursor: refused,
			})
			return
		}
		payload, count, held = payload+cost.add, count+cost.taking, held+cost.tuples
		read.Nodes = append(read.Nodes, *node)
		read.Tuples = append(read.Tuples, walk.tuples[index]...)
		read.Cursor, read.Remaining = cost.shell.Cursor, cost.shell.Remaining
		for _, target := range cost.bringing {
			cut.placed[target] = true
			brought = append(brought, target)
		}
	}
	for _, target := range brought {
		read.Nodes = append(read.Nodes, *contexts[target])
		read.Tuples = append(read.Tuples, walk.contextTuples[target]...)
	}
	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(read); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("encode a page of the tree of %s: %w", walk.key, err))
		return
	}
	if body.Len() > contracts.TreePageMaxBytes {
		s.writeHandlerError(w, r, fmt.Errorf("tree page accounting exceeded its byte bound: %d", body.Len()))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body.Bytes())
}

// treeComma is the comma an element of a JSON array takes before it, after held elements.
func treeComma(held int) int {
	if held == 0 {
		return 0
	}
	return len(",")
}

// registerTreeNodeText registers the display tree of node's text with trees, in the reading its
// kind's own read answers: a comment's and a message's body in the body mode, a typed block's
// content as every read of a block's tree reads it (registerBlockTree), and every other text in the
// latest mode.
func registerTreeNodeText(trees *displayTreeReader, node *model.IssueTreeNode, source blockTreeSource) {
	switch node.Kind {
	case graphstore.KindComment, graphstore.KindMessage:
		trees.body(&node.TextTree, node.Text)
	case refs.BlockNodeKind:
		registerBlockTree(trees, pmdoc.DisplayLatest, &node.TextTree, node.Text, source)
	default:
		trees.text(&node.TextTree, node.Text)
	}
	if trees == nil {
		return
	}
	if node.Decision != nil {
		decision := *node.Decision
		node.Decision = &decision
		registerBlockTree(trees, pmdoc.DisplayLatest, &decision.TextTree, decision.Text, source)
	}
	if node.Ask != nil {
		ask := *node.Ask
		node.Ask = &ask
		trees.textOf(&ask.AnswerTree, ask.Answer)
	}
}

// treeTextMode is the reading of a context node's words: the body mode for a comment's, a
// message's and a block of either, the latest for every other.
func treeTextMode(kind string) pmdoc.DisplayMode {
	switch kind {
	case graphstore.KindComment, graphstore.KindMessage, refs.ItemComment.BlockKind(), refs.ItemMessage.BlockKind():
		return pmdoc.DisplayBody
	}
	return pmdoc.DisplayLatest
}

// indexOf is the index of target in the walk, -1 where the walk holds no such node.
func (walk *issueTreeWalk) indexOf(target refs.Target) int {
	if index, held := walk.at[target]; held {
		return index
	}
	return -1
}

// contextOrder is the walk's context nodes in the order their first namings come, so a cursor
// writes the context it owes in one order.
func (walk *issueTreeWalk) contextOrder() []refs.Target {
	if len(walk.contexts) == 0 {
		return nil
	}
	order := make([]refs.Target, 0, len(walk.contexts))
	seen := make(map[refs.Target]bool, len(walk.contexts))
	for _, names := range walk.names {
		for _, context := range names {
			if !seen[context] {
				seen[context] = true
				order = append(order, context)
			}
		}
	}
	return order
}

// treeSourceDigest binds an identity cursor to the visible source contents and order it read.
// Unlike a max-seq/time cursor, it does not pretend today's legacy readers support history. A
// source change asks the client to restart instead of silently losing or repeating a moved node.
func treeSourceDigest(walk *issueTreeWalk) (string, error) {
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	var encodeError error
	encode := func(value any) {
		if encodeError == nil {
			encodeError = encoder.Encode(value)
		}
	}
	encode(walk.key)
	encode(walk.documents)
	encode(walk.listed)
	// One node at a time, so the digest never holds the walk's JSON at once.
	for index := range walk.nodes {
		encode(&walk.nodes[index])
		encode(walk.tuples[index])
		encode(walk.sources[refs.Target{Kind: walk.nodes[index].Kind, ID: walk.nodes[index].ID}].labels)
	}
	for _, target := range walk.contextOrder() {
		encode(walk.contexts[target])
		encode(walk.contextTuples[target])
	}
	if encodeError != nil {
		return "", fmt.Errorf("encode tree source identity: %w", encodeError)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
