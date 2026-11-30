package api

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// narrowed_reads.go holds what the first-load options of dispatch://INFRA-6679 share: the read
// of one option's value, and the row of a narrowed list that holds some rows whole and the others
// in part. Each option is a query key a route's query struct declares (routes_shapes.go); a
// request without it is answered exactly as before, and a request with it answers a type of its
// own, which the route declares beside its default in Shape.Also, marked routeAnswer.Narrowed.

// queryOption is the one value a query names for key, named, which the caller reads as
// query["<key>"] so the key stands at the read (routes_query_keys_test.go), and "" where the query
// names none. A repeated key, an empty value and a value values does not hold are 400
// INVALID_QUERY naming the values it takes.
func queryOption(key string, named []string, values ...string) (string, error) {
	if named == nil {
		return "", nil
	}
	if len(named) != 1 || !slices.Contains(values, named[0]) {
		return "", errorf(apicode.InvalidQuery, "%s must be absent, or named once as %s", key, strings.Join(values, " or "))
	}
	return named[0], nil
}

// partRow is one row of a narrowed list that holds each row whole or in part: whole where the
// option keeps the row whole, else part, a type of its own that carries the mark of what it
// leaves out. It writes the one it holds. The document declares it as either of the two (anyOf),
// and schemaNames names each instance, so a reader narrows a row by the mark its part carries.
type partRow[W, P any] struct {
	whole *W
	part  *P
}

// wholeRow is row kept whole.
func wholeRow[W, P any](row W) partRow[W, P] { return partRow[W, P]{whole: &row} }

// partOfRow is row, the part of a row a narrowed list answers.
func partOfRow[W, P any](row P) partRow[W, P] { return partRow[W, P]{part: &row} }

// MarshalJSON writes the row it holds.
func (row partRow[W, P]) MarshalJSON() ([]byte, error) {
	if row.whole != nil {
		return json.Marshal(row.whole)
	}
	return json.Marshal(row.part)
}

// JSONSchemaAnyOf is the two shapes a row can take, whole and in part.
func (partRow[W, P]) JSONSchemaAnyOf() []any {
	var whole W
	var part P
	return []any{whole, part}
}

// PrepareJSONSchema leaves the schema the two shapes alone: the struct's own fields are none of
// the JSON it writes, so the object the reflector made of them is no part of the row's shape.
func (partRow[W, P]) PrepareJSONSchema(schema *jsonschema.Schema) error {
	schema.Type = nil
	schema.Properties = nil
	return nil
}

// parseRepliesHeads reads replies=heads (dispatch://INFRA-6679 K7b), which shapes a page of
// threads with their replies, so it takes the page that holds them: paged says the request names
// one, and takes says what it takes on this route. A value but heads, a repeat, and the option
// without the page are 400 INVALID_QUERY.
func parseRepliesHeads(query url.Values, paged bool, takes string) (bool, error) {
	replies, err := queryOption("replies", query["replies"], "heads")
	if err != nil || replies == "" {
		return false, err
	}
	if !paged {
		return false, errorf(apicode.InvalidQuery, "replies=heads shapes a page of threads with their replies, and takes %s", takes)
	}
	return true, nil
}

// threadReply is what the rule of replies=heads reads of one reply of a thread (wholeReplies):
// its id, the entry it answers ("" for the thread's first), when it was written, and whether its
// reply_block holds a quote.
type threadReply struct {
	id      string
	answers string
	at      time.Time
	quotes  bool
}

// wholeReplies is the ids of the replies of one thread that begin a record of their own as the
// dashboard's Threads view reads a thread (thread-records.ts, partsOf), which replies=heads keeps
// whole: the replies read oldest first, a reply that quotes and whose parent's record is on no text
// begins a record, on text, and every other reply joins its parent's record; a reply that answers
// an entry the thread does not hold is read as answering root, whose record is on text where
// rootOnText says so. Such a reply's record draws the reply's own words (ThreadRow.tsx), which the
// other replies' records do not.
func wholeReplies(root string, rootOnText bool, replies []threadReply) map[string]bool {
	ordered := slices.Clone(replies)
	slices.SortStableFunc(ordered, func(one, two threadReply) int { return one.at.Compare(two.at) })
	onText := map[string]bool{root: rootOnText}
	whole := map[string]bool{}
	for _, reply := range ordered {
		parentOnText, held := onText[reply.answers]
		if !held {
			parentOnText = rootOnText
		}
		if reply.quotes && !parentOnText {
			whole[reply.id] = true
			onText[reply.id] = true
			continue
		}
		onText[reply.id] = parentOnText
	}
	return whole
}

// quotes is whether a reply's block holds a quote.
func quotes(block *model.ReplyBlock) bool {
	return block != nil && block.Quote != nil && *block.Quote != ""
}

// commentHead is a reply of a comment or an ask thread under replies=heads that joins its parent's
// record: who wrote it, when, what it answers and whether it was deleted, with none of its words,
// and words_omitted: true. The record it is in reads its thread whole when it opens.
type commentHead struct {
	ID           string      `json:"id"`
	IssueKey     *string     `json:"issue_key"`
	Author       model.Actor `json:"author"`
	ReplyTo      *string     `json:"reply_to"`
	Answers      *string     `json:"answers"`
	AskID        *string     `json:"ask_id"`
	CreatedAt    time.Time   `json:"created_at"`
	DeletedAt    *time.Time  `json:"deleted_at"`
	WordsOmitted bool        `json:"words_omitted" const:"true"`
}

// commentHeadOf is comment as commentHead.
func commentHeadOf(comment model.Comment) commentHead {
	return commentHead{
		ID: comment.ID, IssueKey: comment.IssueKey, Author: comment.Author, ReplyTo: comment.ReplyTo,
		Answers: comment.Answers, AskID: comment.AskID, CreatedAt: comment.CreatedAt, DeletedAt: comment.DeletedAt,
		WordsOmitted: true,
	}
}

// commentReplyRow is one reply of a thread under replies=heads: whole, or its head.
type commentReplyRow = partRow[shapedComment, commentHead]

// commentReplyRows is the replies of one thread under replies=heads, in their order: each reply
// whole names as it was shaped, and every other its head.
func commentReplyRows(replies []shapedComment, whole map[string]bool) []commentReplyRow {
	rows := make([]commentReplyRow, len(replies))
	for index, reply := range replies {
		if whole[reply.ID] {
			rows[index] = wholeRow[shapedComment, commentHead](reply)
			continue
		}
		rows[index] = partOfRow[shapedComment](commentHeadOf(reply.Comment))
	}
	return rows
}

// commentThreadReplies is what the rule of replies=heads reads of a comment thread's replies,
// each answering the comment its answers names, else the thread's first (wholeReplies).
func commentThreadReplies(replies []model.Comment) []threadReply {
	read := make([]threadReply, len(replies))
	for index, reply := range replies {
		read[index] = threadReply{id: reply.ID, answers: deref(reply.Answers), at: reply.CreatedAt, quotes: quotes(reply.ReplyBlock)}
	}
	return read
}

// messageHead is a reply of a message thread under replies=heads that joins its parent's record,
// as commentHead is of a comment thread.
type messageHead struct {
	ID           string      `json:"id"`
	IssueKey     *string     `json:"issue_key"`
	Author       model.Actor `json:"author"`
	InReplyTo    *string     `json:"in_reply_to"`
	CreatedAt    time.Time   `json:"created_at"`
	DeletedAt    *time.Time  `json:"deleted_at"`
	WordsOmitted bool        `json:"words_omitted" const:"true"`
}

// messageReplyRow is one reply of a message thread under replies=heads: whole, or its head.
type messageReplyRow = partRow[shapedMessage, messageHead]
