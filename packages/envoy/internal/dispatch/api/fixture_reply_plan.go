package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The planned copy envoy-dispatch fixture-reply-check reads: the checks of a copy's quoted
// replies, its source's whole block lists, the block links of its text and the copy's own block
// lists, as pure functions of what the loader read. It makes no read and keeps nothing; the
// report it answers goes to the loader's private record.

// The stops of a whole block list, the source's (matchWholeList) or the copy's own
// (compareCopyList).
const (
	wholeListInvalid  = "WHOLE_LIST_INVALID"
	wholeListEmpty    = "WHOLE_LIST_EMPTY"
	wholeListDiffers  = "WHOLE_LIST_DIFFERS"
	wholeListIDAbsent = "WHOLE_LIST_ID_ABSENT"
	copyListInvalid   = "COPY_LIST_INVALID"
	copyListEmpty     = "COPY_LIST_EMPTY"
	copyListDiffers   = "COPY_LIST_DIFFERS"
)

// The reasons a block link is unverified, in the order they are tried.
const (
	linkNotParsed       = "NOT_PARSED"
	linkBlockPin        = "BLOCK_PIN"
	linkDocumentVersion = "DOCUMENT_VERSION"
	linkTargetUnmatched = "TARGET_NOT_MATCHED"
	linkIDAbsent        = "ID_ABSENT"
	linkIDRemapped      = "ID_REMAPPED"
)

// fixtureReplyPlan is what envoy-dispatch fixture-reply-check reads. Every member is required;
// a list may be empty.
type fixtureReplyPlan struct {
	SourceOrigins []string                 `json:"source_origins"`
	CopyOrigins   []string                 `json:"copy_origins"`
	IDs           []fixtureImportIdentity  `json:"ids"`
	Parents       []fixtureReplyPlanParent `json:"parents"`
	Replies       []fixtureReplyPlanReply  `json:"replies"`
	WholeLists    []fixtureReplyPlanList   `json:"whole_lists"`
	Texts         []fixtureReplyPlanText   `json:"texts"`
	CopyLists     []fixtureReplyPlanList   `json:"copy_lists"`
}

// fixtureReplyPlanParent is a post a selected reply quotes or a link reaches: a comment's or a
// message's source body and its fixed digest, which the copy's body is derived from, or an ask's
// approved row, read as the source answered it.
type fixtureReplyPlanParent struct {
	Kind         string          `json:"kind"`
	SourceID     string          `json:"source_id"`
	SourceBody   *string         `json:"source_body"`
	SourceSHA256 string          `json:"source_sha256"`
	Ask          json.RawMessage `json:"ask"`
}

// fixtureReplyPlanReply is one selected reply and its reply_block as the source read answered it.
type fixtureReplyPlanReply struct {
	Kind       string          `json:"kind"`
	SourceID   string          `json:"source_id"`
	ReplyBlock *replyBlockRead `json:"reply_block"`
}

// fixtureReplyPlanList is one block-list answer, unchanged, for the parent kind and source_id
// name: GET /api/v2/comments/{id}/body for a comment, GET /api/v1/messages/{id}/blocks for a
// message.
type fixtureReplyPlanList struct {
	Kind     string          `json:"kind"`
	SourceID string          `json:"source_id"`
	Answer   json.RawMessage `json:"answer"`
}

// fixtureReplyPlanText is one selected copied text and the loader's own label for it.
type fixtureReplyPlanText struct {
	Label string `json:"label"`
	Text  string `json:"text"`
}

// FixtureReplyCheckReport is what envoy-dispatch fixture-reply-check writes.
type FixtureReplyCheckReport struct {
	InputSHA256 string                   `json:"input_sha256"`
	Counts      fixtureReplyCounts       `json:"counts"`
	Replies     []fixtureReplyResult     `json:"replies"`
	WholeLists  []fixtureWholeListResult `json:"whole_lists"`
	Links       []fixtureLinkResult      `json:"links"`
	CopyLists   []fixtureCopyListResult  `json:"copy_lists"`
}

// fixtureReplyCounts is the report counted: what a published receipt may give.
type fixtureReplyCounts struct {
	Replies           int            `json:"replies"`
	Matched           int            `json:"matched"`
	Remapped          int            `json:"remapped"`
	Pending           int            `json:"pending"`
	WholeLists        int            `json:"whole_lists"`
	WholeListsMatched int            `json:"whole_lists_matched"`
	Links             int            `json:"links"`
	UnverifiedLinks   int            `json:"unverified_links"`
	References        int            `json:"references"`
	CopyLists         int            `json:"copy_lists"`
	CopyListsEqual    int            `json:"copy_lists_equal"`
	Stops             map[string]int `json:"stops"`
}

// fixtureReplyResult is one reply's outcome: the copy's id of its quoted block, a wait on its
// parent's whole block list, or a stop.
type fixtureReplyResult struct {
	SourceID      string `json:"source_id"`
	Status        string `json:"status"`
	SourceBlockID string `json:"source_block_id"`
	CopyBlockID   string `json:"copy_block_id"`
	Remapped      bool   `json:"remapped"`
	Stop          string `json:"stop"`
	Reason        string `json:"reason"`
}

// fixtureWholeListResult is one parent's whole-list match: every source block id mapped to the
// copy's by position, or a stop.
type fixtureWholeListResult struct {
	Kind     string                `json:"kind"`
	SourceID string                `json:"source_id"`
	CopyID   string                `json:"copy_id"`
	Status   string                `json:"status"`
	Stop     string                `json:"stop"`
	Reason   string                `json:"reason"`
	Blocks   []fixtureBlockMapping `json:"blocks"`
}

// fixtureLinkResult is one link of a selected text: where it stands, what the server's reference
// grammar reads it as, and whether a copy keeps it on the block it names.
type fixtureLinkResult struct {
	Label           string `json:"label"`
	Offset          int    `json:"offset"`
	Raw             string `json:"raw"`
	InCode          bool   `json:"in_code"`
	Form            string `json:"form"`
	Host            string `json:"host"`
	Origin          string `json:"origin"`
	Kind            string `json:"kind"`
	Item            string `json:"item"`
	IssueKey        string `json:"issue_key"`
	Project         string `json:"project"`
	Session         string `json:"session"`
	Document        string `json:"document"`
	ID              string `json:"id"`
	BlockID         string `json:"block_id"`
	BlockPin        int    `json:"block_pin"`
	DocumentVersion int    `json:"document_version"`
	Status          string `json:"status"`
	Reason          string `json:"reason"`
}

// fixtureCopyListResult is one parent's copy-id comparison.
type fixtureCopyListResult struct {
	Kind     string `json:"kind"`
	SourceID string `json:"source_id"`
	CopyID   string `json:"copy_id"`
	Status   string `json:"status"`
	Stop     string `json:"stop"`
	Reason   string `json:"reason"`
}

// plannedParent is a parent as the copy will store it: its copy id and, for a comment or a
// message, the blocks the copy's fresh index will give its derived body (the prediction), or the
// stop that body met; for an ask, its approved row.
type plannedParent struct {
	kind     refs.ItemKind
	sourceID string
	copyID   string
	blocks   []fixtureCopyBlock
	ask      *model.Ask
	stop     *fixtureReplyStop
}

func planKey(kind, id string) string { return kind + "/" + strings.ToLower(id) }

// CheckFixtureReplies runs every check of a planned copy (fixtureReplyPlan) with no database,
// network or configuration. An input it cannot read is an error; what the copy cannot keep is a
// stop in the report.
func CheckFixtureReplies(input []byte) (FixtureReplyCheckReport, error) {
	sum := sha256.Sum256(input)
	report := FixtureReplyCheckReport{
		InputSHA256: hex.EncodeToString(sum[:]),
		Counts:      fixtureReplyCounts{Stops: map[string]int{}},
		Replies:     []fixtureReplyResult{}, WholeLists: []fixtureWholeListResult{},
		Links: []fixtureLinkResult{}, CopyLists: []fixtureCopyListResult{},
	}
	var plan fixtureReplyPlan
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&plan); err != nil {
		return report, fmt.Errorf("read the planned copy: %w", err)
	}
	if decoder.More() {
		return report, fmt.Errorf("read the planned copy: more than one JSON value")
	}
	if len(plan.SourceOrigins) == 0 || len(plan.CopyOrigins) == 0 || plan.IDs == nil || plan.Parents == nil ||
		plan.Replies == nil || plan.WholeLists == nil || plan.Texts == nil || plan.CopyLists == nil {
		return report, fmt.Errorf("read the planned copy: source_origins and copy_origins (each non-empty), ids, parents, replies, whole_lists, texts and copy_lists are each required")
	}
	preassigned, err := readPreassignedMap(plan.IDs)
	if err != nil {
		return report, fmt.Errorf("read the planned copy's map: %w", err)
	}
	source, copyOrigins := fixtureOrigins(plan.SourceOrigins), fixtureOrigins(plan.CopyOrigins)
	parents, err := planParents(plan.Parents, preassigned.targets, copyOrigins)
	if err != nil {
		return report, err
	}
	matched := map[string]map[string]string{}
	listed := map[string]fixtureWholeListResult{}
	for _, entry := range plan.WholeLists {
		parent, err := listParent(parents, entry, "whole_lists")
		if err != nil {
			return report, err
		}
		key := planKey(string(parent.kind), parent.sourceID)
		if _, twice := listed[key]; twice {
			return report, fmt.Errorf("read the planned copy: whole_lists names %s twice", key)
		}
		result := fixtureWholeListResult{Kind: string(parent.kind), SourceID: parent.sourceID, CopyID: parent.copyID, Blocks: []fixtureBlockMapping{}}
		blocks, stop := matchWholeList(parent, entry.Answer)
		if stop != nil {
			result.Status, result.Stop, result.Reason = "stop", stop.code, stop.reason
			report.Counts.Stops[stop.code]++
		} else {
			result.Status, result.Blocks = "matched", blocks
			report.Counts.WholeListsMatched++
			mapping := make(map[string]string, len(blocks))
			for _, pair := range blocks {
				mapping[pair.Source] = pair.Copy
			}
			matched[key] = mapping
			matched[planKey(string(parent.kind), parent.copyID)] = mapping
		}
		report.WholeLists = append(report.WholeLists, result)
		listed[key] = result
		report.Counts.WholeLists++
	}
	for _, reply := range plan.Replies {
		result := planReply(reply, parents, listed, source, copyOrigins)
		switch result.Status {
		case "matched":
			report.Counts.Matched++
			if result.Remapped {
				report.Counts.Remapped++
			}
		case "pending_whole_list":
			report.Counts.Pending++
		default:
			report.Counts.Stops[result.Stop]++
		}
		report.Counts.Replies++
		report.Replies = append(report.Replies, result)
	}
	scanner := fixtureLinkScanner{
		sourceOrigins: source, copyOrigins: copyOrigins, matched: matched, copyCanonical: strings.TrimSuffix(plan.CopyOrigins[0], "/"),
		both: text.ServerOrigins(plan.CopyOrigins[0], append(append([]string{}, plan.CopyOrigins[1:]...), plan.SourceOrigins...), nil),
	}
	for _, item := range plan.Texts {
		for _, link := range scanner.scan(item.Label, item.Text) {
			switch link.Status {
			case "reference":
				report.Counts.References++
			case "unverified":
				report.Counts.UnverifiedLinks++
				report.Counts.Links++
			default:
				report.Counts.Links++
			}
			report.Links = append(report.Links, link)
		}
	}
	compared := map[string]bool{}
	for _, entry := range plan.CopyLists {
		parent, err := listParent(parents, entry, "copy_lists")
		if err != nil {
			return report, err
		}
		key := planKey(string(parent.kind), parent.sourceID)
		if compared[key] {
			return report, fmt.Errorf("read the planned copy: copy_lists names %s twice", key)
		}
		compared[key] = true
		result := fixtureCopyListResult{Kind: string(parent.kind), SourceID: parent.sourceID, CopyID: parent.copyID, Status: "equal"}
		if stop := compareCopyList(parent, entry.Answer); stop != nil {
			result.Status, result.Stop, result.Reason = "stop", stop.code, stop.reason
			report.Counts.Stops[stop.code]++
		} else {
			report.Counts.CopyListsEqual++
		}
		report.Counts.CopyLists++
		report.CopyLists = append(report.CopyLists, result)
	}
	return report, nil
}

// Stopped says the report holds a stop or a reply still waiting on its parent's whole list.
func (report FixtureReplyCheckReport) Stopped() bool {
	return len(report.Counts.Stops) > 0 || report.Counts.Pending > 0
}

// planParents reads each parent as the copy will store it. A parent named twice, of another
// kind, or with no target in the map is an input the command cannot read.
func planParents(entries []fixtureReplyPlanParent, mapped map[string]string, copyOrigins text.Origins) (map[string]*plannedParent, error) {
	parents := make(map[string]*plannedParent, len(entries))
	for _, entry := range entries {
		kind := refs.ItemKind(entry.Kind)
		if kind != refs.ItemComment && kind != refs.ItemMessage && kind != refs.ItemAsk {
			return nil, fmt.Errorf("read the planned copy: parent kind %q is none of comment, message and ask", entry.Kind)
		}
		from, err := importedUUID("parents.source_id", entry.SourceID)
		if err != nil {
			return nil, fmt.Errorf("read the planned copy: %w", err)
		}
		key := planKey(entry.Kind, from)
		if parents[key] != nil {
			return nil, fmt.Errorf("read the planned copy: parents names %s twice", key)
		}
		copied, found := mapped[entry.Kind+"/"+from]
		if !found {
			return nil, fmt.Errorf("read the planned copy: parent %s has no target in ids", key)
		}
		parent := &plannedParent{kind: kind, sourceID: from, copyID: copied}
		switch {
		case kind == refs.ItemAsk:
			if entry.SourceBody != nil || len(entry.Ask) == 0 {
				return nil, fmt.Errorf("read the planned copy: ask parent %s carries its ask row and no source_body", key)
			}
			var ask model.Ask
			if err := json.Unmarshal(entry.Ask, &ask); err != nil {
				return nil, fmt.Errorf("read the planned copy: ask parent %s: %w", key, err)
			}
			parent.ask = &ask
		case entry.SourceBody == nil || len(entry.Ask) != 0:
			return nil, fmt.Errorf("read the planned copy: %s parent %s carries its source_body and no ask", entry.Kind, key)
		default:
			parent.blocks, parent.stop = predictCopyBlocks(*entry.SourceBody, entry.SourceSHA256, mapped, copyOrigins)
		}
		parents[key] = parent
	}
	return parents, nil
}

// predictCopyBlocks is the blocks a fresh copy index gives a comment or message whose body the
// fixture hook derives from source: the body as the copy stores it (one line ending), split by
// the server's own parser, numbered b1..bN in body order.
func predictCopyBlocks(source, digest string, mapped map[string]string, copyOrigins text.Origins) ([]fixtureCopyBlock, *fixtureReplyStop) {
	derived, _, err := docs.DeriveFixtureItemBody(source, digest, mapped, copyOrigins)
	if err != nil {
		return nil, replyStop(replyStopInput, "derive the copied parent's body: %v", err)
	}
	split := itemblocks.Split(pmdoc.LineFeeds(derived))
	ids, _ := itemblocks.Align(nil, split, 1, nil)
	blocks := make([]fixtureCopyBlock, len(split))
	for index, block := range split {
		blocks[index] = fixtureCopyBlock{id: ids[index], text: block.Text}
	}
	return blocks, nil
}

// listParent is the comment or message parent a block-list entry names.
func listParent(parents map[string]*plannedParent, entry fixtureReplyPlanList, member string) (*plannedParent, error) {
	if entry.Kind != string(refs.ItemComment) && entry.Kind != string(refs.ItemMessage) {
		return nil, fmt.Errorf("read the planned copy: %s kind %q is neither comment nor message", member, entry.Kind)
	}
	parent := parents[planKey(entry.Kind, entry.SourceID)]
	if parent == nil {
		return nil, fmt.Errorf("read the planned copy: %s names %s %s, which parents does not", member, entry.Kind, entry.SourceID)
	}
	return parent, nil
}

// fixtureListBlock is one block of a block-list answer: only its id and text are read.
type fixtureListBlock struct {
	ID   string  `json:"id"`
	Text *string `json:"text"`
}

// readBlockList reads a block-list answer of kind's route: a comment's id, indexed and blocks,
// or a message's indexed and blocks, never its item. id, when not empty, is the comment the
// answer must be. It answers the blocks, or the invalid or empty stop it met.
func readBlockList(kind refs.ItemKind, answer json.RawMessage, id, invalid, empty string) ([]fixtureListBlock, *fixtureReplyStop) {
	var read struct {
		ID      *string            `json:"id"`
		Indexed *bool              `json:"indexed"`
		Blocks  []fixtureListBlock `json:"blocks"`
	}
	if err := json.Unmarshal(answer, &read); err != nil || len(bytes.TrimSpace(answer)) == 0 || bytes.TrimSpace(answer)[0] != '{' {
		return nil, replyStop(invalid, "the answer is no block list: %v", err)
	}
	if read.Indexed == nil {
		return nil, replyStop(invalid, "the answer carries no indexed")
	}
	if kind == refs.ItemComment && id != "" && !strings.EqualFold(deref(read.ID), id) {
		return nil, replyStop(invalid, "the answer is comment %q, not %s", deref(read.ID), id)
	}
	if !*read.Indexed || len(read.Blocks) == 0 {
		return nil, replyStop(empty, "the answer holds no indexed blocks")
	}
	seen := make(map[string]bool, len(read.Blocks))
	for index, block := range read.Blocks {
		if block.ID == "" || block.Text == nil || seen[block.ID] {
			return nil, replyStop(invalid, "block %d of the answer has no id, no text, or an id named before", index)
		}
		seen[block.ID] = true
	}
	return read.Blocks, nil
}

// matchWholeList holds the source's whole block list of a parent to the copy's split of it: each
// answer text, its line endings rewritten as the copy rewrites them, equals the copy's block at
// its position, one for one, and every source id then maps to the copy's id at that position. It
// reads the answer's texts to compare them and keeps none.
func matchWholeList(parent *plannedParent, answer json.RawMessage) ([]fixtureBlockMapping, *fixtureReplyStop) {
	if parent.stop != nil {
		return nil, parent.stop
	}
	blocks, stop := readBlockList(parent.kind, answer, parent.sourceID, wholeListInvalid, wholeListEmpty)
	if stop != nil {
		return nil, stop
	}
	if len(blocks) != len(parent.blocks) {
		return nil, replyStop(wholeListDiffers, "the source answers %d blocks and the copy's split holds %d", len(blocks), len(parent.blocks))
	}
	mapping := make([]fixtureBlockMapping, len(blocks))
	for index, block := range blocks {
		if pmdoc.LineFeeds(*block.Text) != parent.blocks[index].text {
			return nil, replyStop(wholeListDiffers, "source block %s at position %d is not the copy's block %s", block.ID, index+1, parent.blocks[index].id)
		}
		mapping[index] = fixtureBlockMapping{Source: block.ID, Copy: parent.blocks[index].id}
	}
	return mapping, nil
}

// compareCopyList holds the copy's own block list of a parent it has indexed to the prediction
// (predictCopyBlocks), id and text, block for block.
func compareCopyList(parent *plannedParent, answer json.RawMessage) *fixtureReplyStop {
	if parent.stop != nil {
		return parent.stop
	}
	blocks, stop := readBlockList(parent.kind, answer, parent.copyID, copyListInvalid, copyListEmpty)
	if stop != nil {
		return stop
	}
	if len(blocks) != len(parent.blocks) {
		return replyStop(copyListDiffers, "the copy holds %d blocks and the prediction %d", len(blocks), len(parent.blocks))
	}
	for index, block := range blocks {
		predicted := parent.blocks[index]
		if block.ID != predicted.id || *block.Text != predicted.text {
			return replyStop(copyListDiffers, "the copy's block %d is %s, and the prediction %s, or its text differs", index+1, block.ID, predicted.id)
		}
	}
	return nil
}

// planReply checks one selected reply against the parent its reply_block names: an ask part by
// the approved row's id, a comment's or a message's block by its excerpt, decided by the parent's
// whole list where one was matched or more than one block matches.
func planReply(
	reply fixtureReplyPlanReply, parents map[string]*plannedParent, listed map[string]fixtureWholeListResult,
	source, copyOrigins text.Origins,
) fixtureReplyResult {
	result := fixtureReplyResult{SourceID: reply.SourceID}
	finish := func(id string, stop *fixtureReplyStop) fixtureReplyResult {
		switch {
		case stop != nil && stop.code == replyStopDuplicate:
			result.Status = "pending_whole_list"
			result.Reason = stop.reason
		case stop != nil:
			result.Status, result.Stop, result.Reason = "stop", stop.code, stop.reason
		default:
			result.Status, result.CopyBlockID, result.Remapped = "matched", id, id != result.SourceBlockID
		}
		return result
	}
	if reply.ReplyBlock == nil {
		return finish("", replyStop(replyStopInput, "reply_block is absent"))
	}
	block := reply.ReplyBlock.ReplyBlock
	result.SourceBlockID = block.BlockID
	if (block.Quote == nil) != (block.Occurrence == nil) {
		return finish("", replyStop(replyStopInput, "reply_block.quote and occurrence are stored together"))
	}
	if stop := checkFixtureReplyState(block); stop != nil {
		return finish("", stop)
	}
	kind, owner, _, stop := fixtureReplyNode(block)
	if stop != nil {
		return finish("", stop)
	}
	quotable := reply.Kind == "message" && kind == refs.ItemMessage || reply.Kind == "comment" && (kind == refs.ItemComment || kind == refs.ItemAsk)
	parent := parents[planKey(string(kind), owner)]
	if !quotable || parent == nil {
		return finish("", replyStop(replyStopInput, "reply_block.node names %s %s, which no parent of a %s can be", kind, owner, reply.Kind))
	}
	if kind == refs.ItemAsk {
		return finish(checkFixtureAskPart(block, *parent.ask, source, copyOrigins))
	}
	if parent.stop != nil {
		return finish("", parent.stop)
	}
	matches := replyBlockMatches(block, parent.blocks, source)
	list, found := listed[planKey(string(kind), parent.sourceID)]
	if !found {
		return finish(chooseFixtureReplyBlock(block, matches, "", copyOrigins))
	}
	if list.Stop != "" {
		return finish("", replyStop(list.Stop, "%s", list.Reason))
	}
	for _, pair := range list.Blocks {
		if pair.Source == block.BlockID {
			return finish(chooseFixtureReplyBlock(block, matches, pair.Copy, copyOrigins))
		}
	}
	return finish("", replyStop(wholeListIDAbsent, "the source's whole list holds no block %s", block.BlockID))
}

// fixtureLinkScanner lists the links of selected copied texts. both is the copy's origins with
// the source's served beside them, so a dashboard address of either reads as the page it is.
type fixtureLinkScanner struct {
	sourceOrigins, copyOrigins, both text.Origins
	copyCanonical                    string
	matched                          map[string]map[string]string
}

var (
	atVersion       = regexp.MustCompile(`@v([0-9]+)`)
	markdownAddress = regexp.MustCompile(`\]\(([/#][^)\s]*)\)`)
	blockFragment   = regexp.MustCompile(`#b-([^@\s)\]>"'` + "`" + `]*)(?:@v([0-9]+))?`)
)

// scan lists every link of body that has a `#b-` part or names a whole document, whatever its
// form: each reference span the server's grammar finds (text.ReferenceSpans), each markdown link
// address that starts with `/` or `#`, and each other `#b-` part, read as one word.
func (scanner fixtureLinkScanner) scan(label, body string) []fixtureLinkResult {
	links := []fixtureLinkResult{}
	spans := text.ReferenceSpans(body)
	_, code := text.ExtractSpans(body, scanner.both, spans, false)
	covered := make([][2]int, 0, len(spans))
	for _, span := range spans {
		covered = append(covered, [2]int{span[0], span[1]})
		raw := text.SpanReference(body, span[0], span[1])
		if raw == "" {
			continue
		}
		form := "url"
		if strings.HasPrefix(raw, "dispatch://") {
			form = "dispatch"
		}
		if link, ok := scanner.read(label, raw, raw, form, span[0], text.InCode(code, span[0])); ok {
			links = append(links, link)
		}
	}
	for _, match := range markdownAddress.FindAllStringSubmatchIndex(body, -1) {
		start, end := match[2], match[3]
		covered = append(covered, [2]int{start, end})
		raw := body[start:end]
		resolved := raw
		if strings.HasPrefix(raw, "/") {
			resolved = scanner.copyCanonical + raw
		}
		if link, ok := scanner.read(label, raw, resolved, "relative", start, text.InCode(code, start)); ok {
			links = append(links, link)
		}
	}
	for at := 0; ; {
		index := strings.Index(body[at:], "#b-")
		if index < 0 {
			break
		}
		index += at
		at = index + len("#b-")
		if insideAny(covered, index) {
			continue
		}
		start, end := wordAround(body, index)
		covered = append(covered, [2]int{start, end})
		raw := body[start:end]
		link, _ := scanner.read(label, raw, raw, "relative", start, text.InCode(code, start))
		links = append(links, link)
	}
	return links
}

// read is one link: raw as written, resolved as the grammar reads it (a relative address joined
// to the copy's canonical origin). ok is false for a link that is neither a block link nor a
// document reference.
func (scanner fixtureLinkScanner) read(label, raw, resolved, form string, offset int, inCode bool) (fixtureLinkResult, bool) {
	link := fixtureLinkResult{Label: label, Offset: offset, Raw: raw, InCode: inCode, Form: form}
	document, _, _ := strings.Cut(resolved, "#")
	if address, err := url.Parse(resolved); err == nil && form != "dispatch" {
		if form == "url" {
			link.Host = strings.ToLower(address.Hostname())
			link.Origin = scanner.originOf(link.Host)
		}
		// The query is the link's, never the request's, so it is parsed from the text as written,
		// as unstorableQuery parses a frame's: the package's guards (TestNoV2HandlerReadsTheRawQuery,
		// TestEveryQueryKeyAHandlerReadsIsNamedByItsParameters) read address.Query() as a request's.
		_, written, _ := strings.Cut(document, "?")
		parameters, _ := url.ParseQuery(written)
		for _, name := range []string{"v", "version"} {
			if number, err := strconv.Atoi(parameters.Get(name)); err == nil && number > 0 {
				link.DocumentVersion = number
			}
		}
	}
	if found := atVersion.FindStringSubmatch(document); found != nil {
		link.DocumentVersion, _ = strconv.Atoi(found[1])
	}
	ref, parsed := text.Ref{}, false
	if strings.Contains(resolved, "://") {
		ref, parsed = text.LocateSpan(resolved, scanner.both, false)
	}
	if parsed {
		link.Kind, link.Item, link.IssueKey, link.Project = ref.Kind, ref.Item, ref.IssueKey, ref.Project
		link.Session, link.Document, link.ID = ref.Session, ref.Document, ref.ID
		if ref.Kind == "artifact" || ref.Kind == "block" && ref.Item == "" {
			link.Document = ref.ID
		}
	}
	hasBlock := strings.Contains(resolved, "#b-")
	if parsed && ref.Kind == "block" {
		link.BlockID, link.BlockPin = ref.Block, ref.Pin
	} else if found := blockFragment.FindStringSubmatch(resolved); found != nil {
		link.BlockID = found[1]
		link.BlockPin, _ = strconv.Atoi(found[2])
	}
	if !hasBlock {
		if link.DocumentVersion == 0 && !(parsed && ref.Kind == "artifact") {
			return link, false
		}
		link.Status = "reference"
		return link, true
	}
	link.Status, link.Reason = "unverified", scanner.unverified(link, parsed && ref.Kind == "block")
	if link.Reason == "" {
		link.Status = "verified"
	}
	return link, true
}

// unverified is the first reason a block link is not kept on its block, "" for one that is: the
// grammar reads it as a block of a comment or a message, it pins neither block nor document, its
// parent's whole list matched, and its id maps to the same id.
func (scanner fixtureLinkScanner) unverified(link fixtureLinkResult, block bool) string {
	switch {
	case !block:
		return linkNotParsed
	case link.BlockPin > 0:
		return linkBlockPin
	case link.DocumentVersion > 0:
		return linkDocumentVersion
	}
	mapping := scanner.matched[planKey(link.Item, link.ID)]
	if (link.Item != string(refs.ItemComment) && link.Item != string(refs.ItemMessage)) || mapping == nil {
		return linkTargetUnmatched
	}
	copied, found := mapping[link.BlockID]
	switch {
	case !found:
		return linkIDAbsent
	case copied != link.BlockID:
		return linkIDRemapped
	}
	return ""
}

// originOf says which origins list serves host: "source", "copy", "both" or "".
func (scanner fixtureLinkScanner) originOf(host string) string {
	inSource, inCopy := false, false
	for _, served := range scanner.sourceOrigins.Hosts() {
		inSource = inSource || served == host
	}
	for _, served := range scanner.copyOrigins.Hosts() {
		inCopy = inCopy || served == host
	}
	switch {
	case inSource && inCopy:
		return "both"
	case inSource:
		return "source"
	case inCopy:
		return "copy"
	}
	return ""
}

func insideAny(spans [][2]int, offset int) bool {
	for _, span := range spans {
		if offset >= span[0] && offset < span[1] {
			return true
		}
	}
	return false
}

// wordAround is the word of body that holds offset: the run around it of characters that are
// not space and none of the brackets and quotes that end a link in text.
func wordAround(body string, offset int) (int, int) {
	ends := func(c byte) bool { return c <= ' ' || strings.IndexByte("()<>[]\"'`", c) >= 0 }
	start, end := offset, offset
	for start > 0 && !ends(body[start-1]) {
		start--
	}
	for end < len(body) && !ends(body[end]) {
		end++
	}
	return start, end
}
