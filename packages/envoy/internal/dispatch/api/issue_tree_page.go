package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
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

// treeQuery is what one tree read reads, as parseIssueTreeQuery reads it off the request of GET
// /api/v1/issues/{key}/tree or of its /api/v2 successor: the digest of its reader
// (treeReaderDigest), the position its comment page starts after, nil for the first comment page,
// its cursor, nil for the first page of a comment page, and its selection: the view it names, or
// the kinds it filters by, sorted and each once, both empty for the whole walk; and frame, whether
// a filter view asked frame=1 for its filter counts and marked memo, which a fixed scope always
// answers and so never records.
type treeQuery struct {
	reader string
	before *treeCommentPosition
	cursor *treeCursor
	view   string
	kinds  []string
	frame  bool
}

// parseIssueTreeQuery reads the query of GET /api/v1/issues/{key}/tree, or the one
// getIssueTreeV2 rebuilds from GET /api/v2/issues/{key}/tree's decoded query, for who, refusing
// 400 INVALID_QUERY a view, v, version, cursor, comments_before, session or frame given twice; any
// version; a kind beside view or v, an empty or unknown kind, and the generic block; an empty or
// unknown view, plan among them; a frame without view, beside kind, or other than 1, 0, true or
// false; v without view, a v that is no version number, and every other v, since the route serves
// no historical content (selectQuery); a comments_before of another shape; and a cursor of another
// shape, one answered to another reader, for another view, kind filter or frame, or beside another
// comments_before.
func parseIssueTreeQuery(values url.Values, who model.Actor) (treeQuery, error) {
	asked := treeQuery{reader: treeReaderDigest(who)}
	for _, name := range []string{"view", "v", "version", "cursor", "comments_before", "session", "frame"} {
		if len(values[name]) > 1 {
			return treeQuery{}, errorf(apicode.InvalidQuery, "%s is given once", name)
		}
	}
	if err := asked.selectQuery(values); err != nil {
		return treeQuery{}, err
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
		case cursor.View != asked.view || !slices.Equal(cursor.Kinds, asked.kinds) || cursor.Frame != asked.frame:
			return treeQuery{}, errorf(apicode.InvalidQuery, "cursor was answered for another view or kind filter: read the first page again")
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

// selects reports whether q names a view or a kind: a read that selects from the walk rather
// than answering its retained skeleton.
func (q treeQuery) selects() bool {
	return q.view != "" || len(q.kinds) != 0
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

// treeCursor is what a cursor of either version's tree route names: its reader (treeReaderDigest),
// the comments_before its pages are read beside, "" for the first comment page, the floor and the
// ceiling of that comment page (treeCommentWindow), both "" for a page of no comments, the node its
// page starts at, the context nodes owed to the pages after it - each one the node a 413 refused
// would have brought, which the first later page whose node names it answers - and the view or the
// sorted kinds its pages were selected by, with whether a filter view's pages were framed
// (frame=1), which a request that sends it back must name again. It is written as JSON in URL
// base64 with no padding.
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
	View    string      `json:"view,omitempty"`
	Kinds   []string    `json:"kinds,omitempty"`
	Frame   bool        `json:"frame,omitempty"`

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
	if err := decoder.Decode(&cursor); err != nil || cursor.Reader == "" || cursor.Issue == "" || cursor.Source == "" || cursor.Kind == "" || cursor.ID == "" {
		return treeCursor{}, false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return treeCursor{}, false
	}
	if !validTreeView(cursor.View) || cursor.View != "" && len(cursor.Kinds) != 0 || cursor.Frame && (cursor.View == "" || treeScope(cursor.View)) {
		return treeCursor{}, false
	}
	for index, kind := range cursor.Kinds {
		if !validTreeKind(kind) || index > 0 && cursor.Kinds[index-1] >= kind {
			return treeCursor{}, false
		}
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

// writeIssueTreePage writes the planner's bounded page, typed refusal or error. Page state and
// continuation work belong to the planner; only this handler chooses HTTP status and encoding.
func (s *server) writeIssueTreePage(w http.ResponseWriter, r *http.Request, planner *treePagePlanner) {
	result, err := planner.page()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	switch {
	case result.tooLarge != nil:
		code, status := refusalPair(r, apicode.TreeNodeTooLarge)
		result.tooLarge.Code = code
		WriteJSON(w, status, result.tooLarge)
	case result.contextTooLarge != nil:
		code, status := refusalPair(r, apicode.TreeNodeContextTooLarge)
		result.contextTooLarge.Code = code
		WriteJSON(w, status, result.contextTooLarge)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(result.body)
	}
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
	if node.Result != nil {
		result := *node.Result
		node.Result = &result
		trees.text(&result.ObservedTree, result.Observed)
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
	if walk.counts != nil {
		encode(walk.counts)
	}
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
