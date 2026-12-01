package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The cursor of the tree read: what a page that is not the last answers, and what a later page
// names to read on from where the page before it ended (issueTreeBuilder.window), at the cut of the
// store the read's first page read (issueTreeReadCut), beside the comments_before that page was read
// with (cursorBesideCommentsBefore).

// treeCursor is the cursor of a page that starts at the node of kind and id and names no cut of the
// store: its address, `<kind>:<id>`, in URL base64 with no padding. A server of the release before
// wrote every cursor so, and a page read through one reads the head (issueTreeReadCut).
func treeCursor(kind, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(kind + ":" + id))
}

// treePosition is what a cursor names (parseTreeCursor): node, the node its page starts at; cut,
// the cut of the store the read's first page read, the zero cut where it names none; documents,
// the digest of the documents whose blocks that page's skeleton opened (treeDocumentsDigest), ""
// for a read with a view and where it names no cut; and before, the comments_before that page was
// read with, which each later page is read beside again, nil for a read with none (R8).
type treePosition struct {
	node      refs.Target
	cut       refs.TreeCut
	documents string
	before    *refs.CommentPosition
}

// cursor is the cursor that names position: treeCursor's, then cutPart's. A page read through it
// reads the store at that cut again (issueTreeReadCut), and with its comments_before the comment
// page the read's first page read.
func (position treePosition) cursor() string {
	return treeCursor(position.node.Kind, position.node.ID) + position.cutPart()
}

// treeCursorBeforeMark is what a cursor writes before the comments_before it names (cutPart): a
// character neither URL base64, a decimal, a digest's hex nor a position holds.
const treeCursorBeforeMark = "~"

// cutPart is what the cursor that names position writes after treeCursor's, whatever node it
// starts at: the cut's seq and its time in microseconds since the Unix epoch, the precision
// Postgres keeps, each in decimal, and the documents' digest where the read has one, each after a
// dot, which URL base64 never holds; then, of a comments_before read, its position as
// comments_before writes it (refs.CommentPosition's String), after treeCursorBeforeMark. A cut of
// seq 0, the head of a store whose tuple log is empty, writes no dot, and a read with no
// comments_before no mark, so the cursor of a read of neither is treeCursor's alone.
func (position treePosition) cutPart() string {
	var part string
	if position.cut.ReadSeq != 0 {
		part = "." + strconv.FormatInt(position.cut.ReadSeq, 10) + "." + strconv.FormatInt(position.cut.At.UnixMicro(), 10)
		if position.documents != "" {
			part += "." + position.documents
		}
	}
	if position.before != nil {
		part += treeCursorBeforeMark + position.before.String()
	}
	return part
}

// startingAt is position with the node of kind and id as the node its page starts at.
func (position treePosition) startingAt(kind, id string) treePosition {
	position.node = refs.Target{Kind: kind, ID: id}
	return position
}

// treeCursorEarliestMicros is the earliest time a cursor may name, in microseconds since the Unix
// epoch: 4714-11-24 BC, the earliest Postgres's timestamptz holds, which refuses an earlier time
// bound to a statement with an error that is no refusal of the request. It holds every later time
// a cursor's microseconds can name, so a cursor's time has no upper bound of its own.
const treeCursorEarliestMicros = -210866803200000000

// parseTreeCursor reads a cursor treePosition.cursor or treeCursor wrote, and false for a cursor
// of another shape: one whose time is earlier than Postgres holds (treeCursorEarliestMicros), one
// whose digest is not treeDocumentsDigest's lowercase hex, and one whose comments_before is no
// position refs.ParseCommentPosition reads, among them.
func parseTreeCursor(cursor string) (treePosition, bool) {
	var position treePosition
	if rest, written, marked := strings.Cut(cursor, treeCursorBeforeMark); marked {
		before, parsed := refs.ParseCommentPosition(written)
		if !parsed {
			return treePosition{}, false
		}
		cursor, position.before = rest, &before
	}
	parts := strings.Split(cursor, ".")
	switch len(parts) {
	case 1:
	case 3, 4:
		seq, seqErr := strconv.ParseInt(parts[1], 10, 64)
		micros, atErr := strconv.ParseInt(parts[2], 10, 64)
		if seqErr != nil || atErr != nil || seq <= 0 || micros < treeCursorEarliestMicros {
			return treePosition{}, false
		}
		position.cut = refs.TreeCut{ReadSeq: seq, At: time.UnixMicro(micros).UTC()}
		if len(parts) == 4 {
			notLowerHex := func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') }
			if len(parts[3]) != treeDocumentsDigestSize*2 || strings.ContainsFunc(parts[3], notLowerHex) {
				return treePosition{}, false
			}
			position.documents = parts[3]
		}
	default:
		return treePosition{}, false
	}
	address, err := base64.RawURLEncoding.DecodeString(parts[0])
	kind, id, named := strings.Cut(string(address), ":")
	if err != nil || !named {
		return treePosition{}, false
	}
	position.node = refs.Target{Kind: kind, ID: id}
	return position, true
}

// malformedTreeCursor is the refusal of a cursor of the tree of key that parseTreeCursor does not
// read, which serveIssueTree answers before the read opens its transaction.
func malformedTreeCursor(key string) error {
	return errorf(http.StatusBadRequest, "INVALID_QUERY", "cursor is no cursor a page of the tree of %s answered: read the first page again", key)
}

// cursorBesideCommentsBefore is the refusal of a cursor of the tree of key beside a comments_before
// its page was not read with, nil where the two agree: named is the comments_before the cursor's
// page was read with (treePosition's before) and beside the one the request gives, each nil for
// none. A comments_before page that ends at the page size or at issueTreePageBytes answers a
// cursor the reader sends back beside the same comments_before, and a page read with none answers
// one it sends back with none (R8). serveIssueTree answers the refusal before the read opens its
// transaction.
func cursorBesideCommentsBefore(key string, named, beside *refs.CommentPosition) error {
	switch {
	case named == nil && beside == nil:
		return nil
	case named == nil:
		return errorf(http.StatusBadRequest, "INVALID_QUERY",
			"cursor is of a page of the tree of %s read with no comments_before, and comments_before %s is beside it: read comments_before, %s, with no cursor, and send each cursor its page answers beside it",
			key, beside.String(), refs.CommentPositionShape)
	case beside == nil:
		return errorf(http.StatusBadRequest, "INVALID_QUERY",
			"cursor is of the page of the tree of %s read with comments_before %s, and no comments_before is beside it: send it beside comments_before=%s, the %s of that page",
			key, named.String(), named.String(), refs.CommentPositionShape)
	case !named.MadeAt.Equal(beside.MadeAt) || named.ID != beside.ID:
		return errorf(http.StatusBadRequest, "INVALID_QUERY",
			"cursor is of the page of the tree of %s read with comments_before %s, not %s: send it beside the comments_before, %s, of the page that answered it",
			key, named.String(), beside.String(), refs.CommentPositionShape)
	}
	return nil
}

// cursorPastHead is the refusal of a cursor of the tree of key whose seq is past head, the newest
// seq of the store, which no page answered: issueTreeReadCut answers it before the walk.
func cursorPastHead(key string, seq, head int64) error {
	return errorf(http.StatusBadRequest, "INVALID_QUERY",
		"cursor names seq %d, past %d, the newest of the store: it is no cursor a page of the tree of %s answered; read the first page again", seq, head, key)
}

// treeDocumentsDigestSize is how many bytes of SHA-256 a cursor's digest of the documents keeps.
const treeDocumentsDigestSize = 8

// treeDocumentsDigest is the digest of the documents whose blocks the skeleton opens
// (docs.Skeleton's Documents, readSkeleton), which a cursor carries: the first
// treeDocumentsDigestSize bytes of the SHA-256 of their ref_keys in byte order, each ended by a
// newline, in hex.
func treeDocumentsDigest(documents map[string]bool) string {
	digest := sha256.New()
	for _, document := range slices.Sorted(maps.Keys(documents)) {
		digest.Write([]byte(document + "\n"))
	}
	return hex.EncodeToString(digest.Sum(nil)[:treeDocumentsDigestSize])
}
