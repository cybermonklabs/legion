package api

// quoted_comments.go is the versioned anchor: POST
// /api/v2/issues/{key}/quoted-comments and POST /api/v2/artifacts/{id}/quoted-comments write the
// comment the comments routes write (writeComment), anchored by the text its quote was read from
// and its place there, which the server finds in the current text (docs.Service.MarkPlace). Only
// /api/v2 serves them, so a build without them answers 404 NO_ROUTE and anchors nothing on text
// its reader did not read.
// A client never resends a refused quoted comment through /comments: that route resolves its
// quote against the current text, not the version the reader quoted.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// quotedAnchorDescription is what both quoted-comment routes say of quoted, the anchor they take.
const quotedAnchorDescription = "quoted names the document (artifact, its id or slug), the quote, and the text it was " +
	"read from: exactly one of token, the token (sha256: and 64 lowercase hex digits) of the text read the reader quoted, which " +
	"needs place, and version, the number of a stored version, which needs exactly one of place and occurrence. place " +
	"is first_block and last_block, the ids of the top-level blocks holding the quote's first and last characters, as " +
	"the text read's markdown_tree names them (attrs.blockId), with prefix, text the first block holds just before the " +
	"quote, and suffix, text the last block holds just after it, either of them empty. The block ids are equal for " +
	"a quote within one block. occurrence is which match of the quote in that version it is, counted from 0. " +
	"Each is read against the document's text as one run, one space " +
	"between two blocks and each run of white space one space. A prefix or a suffix longer than 256 characters " +
	"(Unicode code points, counted as sent) is 400 INVALID_ANCHOR; up to 32 is recommended. The token's form is " +
	"checked and nothing else: the server resolves by the place whatever the token says. It marks the one place of " +
	"the current text where the quote stands at the place, a block named by its id: none is 409 " +
	"QUOTE_PLACE_NOT_FOUND, several 409 " +
	"QUOTE_PLACE_AMBIGUOUS. With version, that version must hold the quote first: 404 VERSION_NOT_FOUND for a number " +
	"the document has no version of, and 409 QUOTE_NOT_IN_VERSION for no occurrence-th match, no match at the place, " +
	"or a place naming an id that version does not prove for the block holding the quote (only a typed block keeps " +
	"its id from version to version); a place it holds twice is 409 QUOTE_PLACE_AMBIGUOUS. An occurrence takes the " +
	"place from that version: each endpoint block's whole text around the quote, and a typed block's id, so an untyped " +
	"block is found by its whole text, and two current blocks holding it are 409 QUOTE_PLACE_AMBIGUOUS, even when " +
	"only one complete quote would match. With version and place, each id must be a typed block's id that the " +
	"version's stored text names and its blocks read lists (include=blocks on /api/v2, blocks=true on /api/v1; " +
	"untyped blocks are not listed). An endpoint with no surviving id must have exactly one current top-level " +
	"block with that whole text, whatever its marks, attributes or node type. The search and mark are one joined " +
	"mutation (docs.Service.MarkPlace). A refusal writes no comment, no mark and no version. An untyped pinned " +
	"block is found by text, not historical identity: if it is deleted and another block is edited to its exact " +
	"text, the comment lands on those words. Block ids follow settlement's duplicate-id repair too: an anchor " +
	"taken before a copy is inserted above its block can land on the copy after repair keeps the id on the first " +
	"block. A malformed combination, an empty quote or block id, or a negative occurrence is 400 INVALID_ANCHOR " +
	"naming its member. A non-document is 400 NOT_DOCUMENT. A build without these routes answers 404 NO_ROUTE; " +
	"never send the same comment through /comments instead."

// quotedCommentInput is the body of the two quoted-comment routes: the comments routes' body
// (commentInput) with the anchor replaced by quoted, which is required. A quoted comment starts a
// thread, so the reply members (reply_to, reply_to_block, ask_id) are refused (writeQuotedComment).
type quotedCommentInput struct {
	commentFields
	// Quoted is the versioned anchor. omitempty keeps its schema a bare reference, since the
	// decoder never writes the body back.
	Quoted *quotedAnchorInput `json:"quoted,omitempty" required:"true"`
}

// quotedAnchorInput is a versioned anchor: the document, the quote, and the text it was read from,
// a text read's token with the quote's place, or a stored version's number with its place or the
// quote's occurrence (quotedAnchorDescription).
type quotedAnchorInput struct {
	// Artifact is the document's id or slug.
	Artifact string `json:"artifact" required:"true"`
	// Quote is the quoted text.
	Quote string `json:"quote" required:"true"`
	// Token is the token of the text read the quote was read from: sha256: and 64 lowercase hex
	// digits, checked for that form alone and never stored.
	Token *string `json:"token,omitempty"`
	// Version is the number of the stored version the quote was read from.
	Version *int `json:"version,omitempty"`
	// Place is where the quote stands in the text it was read from.
	Place *quotedPlaceInput `json:"place,omitempty"`
	// Occurrence is which match of the quote in Version it is, counted from 0.
	Occurrence *int `json:"occurrence,omitempty"`
}

// quotedPlaceInput is a quote's place: the top-level blocks holding its first and last
// characters, and the text just before and after it in them.
type quotedPlaceInput struct {
	FirstBlock string `json:"first_block" required:"true"`
	LastBlock  string `json:"last_block" required:"true"`
	Prefix     string `json:"prefix"`
	Suffix     string `json:"suffix"`
}

// maxQuotedContext is how many characters, Unicode code points counted as sent, a place's prefix
// or suffix may hold: far more than telling two places apart takes (up to 32 is recommended), and
// a bound on the text a request asks the place search (pmdoc.FindPlace) to find.
const maxQuotedContext = 256

// quotedAnchor is a versioned anchor whose members hold to their form (readQuotedAnchor): the
// document's id or slug, the quote, its place, and the version and the occurrence where it names
// them. A token names no text the server keeps, so it is not carried past its form.
type quotedAnchor struct {
	artifact            string
	quote               string
	place               pmdoc.QuotePlace
	version, occurrence *int
}

// createIssueQuotedCommentV2 answers POST /api/v2/issues/{key}/quoted-comments: a quoted comment
// on one of the issue's documents (writeQuotedComment).
func (s *server) createIssueQuotedCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	s.writeQuotedComment(w, r, issueOwner(key))
}

// createArtifactQuotedCommentV2 answers POST /api/v2/artifacts/{id}/quoted-comments: a quoted
// comment on a project document (writeQuotedComment), whose owner is read as the comments route
// reads it, so an issue's document is ARTIFACT_LINKED.
func (s *server) createArtifactQuotedCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	owner, ok := s.documentOwnerForHandler(w, r)
	if !ok {
		return
	}
	s.writeQuotedComment(w, r, owner)
}

// writeQuotedComment writes the quoted comment the decoded body asks on owner: the comment
// writeComment writes, its anchor resolved by quotedAnchorResolver. The anchor input it hands
// writeComment names the anchor's document alone, which is what writeComment's rules of an
// anchored comment read: a reply carries none, and a comment on a document decides its mentions'
// routes (resolveCommentDeliveries).
func (s *server) writeQuotedComment(w http.ResponseWriter, r *http.Request, owner owner) {
	input := v2Body[quotedCommentInput](r)
	if input.ReplyTo != nil || input.ReplyToBlock != nil || input.AskID != nil {
		writeError(w, r, apicode.InvalidComment, "a quoted comment starts a thread: it takes no reply_to, reply_to_block or ask_id")
		return
	}
	anchor, err := readQuotedAnchor(input.Quoted)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	comment := commentInput{commentFields: input.commentFields, Anchor: &model.AnchorInput{Artifact: anchor.artifact}}
	s.writeComment(w, r, owner, comment, s.quotedAnchorResolver(anchor))
}

// readQuotedAnchor is input read as a versioned anchor, or 400 INVALID_ANCHOR naming the member
// that does not hold to its form: no quoted, no quote or an empty one, no artifact, both or
// neither of token and version, a token of another form, no place beside a token, an occurrence
// beside a token, both or neither of place and occurrence beside a version, an occurrence below 0,
// an empty block id, and a prefix or a suffix longer than maxQuotedContext characters.
func readQuotedAnchor(input *quotedAnchorInput) (quotedAnchor, error) {
	if input == nil {
		return quotedAnchor{}, errorf(apicode.InvalidAnchor, "quoted is required: the quote, the text it was read from (token or version) and its place there")
	}
	artifact := strings.TrimSpace(input.Artifact)
	switch {
	case strings.TrimSpace(input.Quote) == "":
		return quotedAnchor{}, errorf(apicode.InvalidAnchor, "quoted.quote is required and must hold text")
	case artifact == "":
		return quotedAnchor{}, errorf(apicode.InvalidAnchor, "quoted.artifact is required: the document's id or slug")
	case (input.Token == nil) == (input.Version == nil):
		return quotedAnchor{}, errorf(apicode.InvalidAnchor, "quoted takes exactly one of token, the token of the text read the quote came from, and version, the number of a stored version")
	}
	if input.Token != nil {
		switch {
		case !isTextToken(*input.Token):
			return quotedAnchor{}, errorf(apicode.InvalidAnchor, "quoted.token must be sha256: and 64 lowercase hex digits, a text read's token")
		case input.Place == nil:
			return quotedAnchor{}, errorf(apicode.InvalidAnchor, "quoted.place is required beside quoted.token")
		case input.Occurrence != nil:
			return quotedAnchor{}, errorf(apicode.InvalidAnchor, "quoted.occurrence is taken beside quoted.version alone; beside quoted.token, place names where the quote stands")
		}
	} else if (input.Place == nil) == (input.Occurrence == nil) {
		return quotedAnchor{}, errorf(apicode.InvalidAnchor, "beside quoted.version, quoted takes exactly one of place and occurrence")
	}
	if input.Occurrence != nil && *input.Occurrence < 0 {
		return quotedAnchor{}, errorf(apicode.InvalidAnchor, "quoted.occurrence counts the quote's matches from 0, so it must be 0 or more")
	}
	anchor := quotedAnchor{artifact: artifact, quote: input.Quote, version: input.Version, occurrence: input.Occurrence}
	if place := input.Place; place != nil {
		switch {
		case strings.TrimSpace(place.FirstBlock) == "":
			return quotedAnchor{}, errorf(apicode.InvalidAnchor, "quoted.place.first_block must name the block holding the quote's first character")
		case strings.TrimSpace(place.LastBlock) == "":
			return quotedAnchor{}, errorf(apicode.InvalidAnchor, "quoted.place.last_block must name the block holding the quote's last character")
		case utf8.RuneCountInString(place.Prefix) > maxQuotedContext:
			return quotedAnchor{}, errorf(apicode.InvalidAnchor, "quoted.place.prefix is at most %d characters", maxQuotedContext)
		case utf8.RuneCountInString(place.Suffix) > maxQuotedContext:
			return quotedAnchor{}, errorf(apicode.InvalidAnchor, "quoted.place.suffix is at most %d characters", maxQuotedContext)
		}
		anchor.place = pmdoc.QuotePlace{FirstBlockID: place.FirstBlock, LastBlockID: place.LastBlock, Prefix: place.Prefix, Suffix: place.Suffix}
	}
	return anchor, nil
}

// isTextToken reports whether token is written as a text read writes its token: sha256: and the
// 64 lowercase hex digits of a digest.
func isTextToken(token string) bool {
	digits, prefixed := strings.CutPrefix(token, "sha256:")
	if !prefixed || len(digits) != 64 {
		return false
	}
	for _, digit := range []byte(digits) {
		if (digit < '0' || digit > '9') && (digit < 'a' || digit > 'f') {
			return false
		}
	}
	return true
}

// quotedAnchorResolver is the anchor resolver of a quoted comment (writeComment): it reads the
// document input names as resolveAnchor reads it, one of owner's (loadAnchorArtifact), marks the
// one place anchor names (docs.Service.MarkPlace, whose search and mark are one joined mutation),
// and pins the version the mark stands in (snapshotAnchor).
func (s *server) quotedAnchorResolver(anchor quotedAnchor) commentAnchorResolver {
	return func(ctx context.Context, tx pgx.Tx, owner owner, input *model.AnchorInput, kind docs.MarkKind, rowID string, actor model.Actor) (*model.Anchor, string, *docs.VersionResult, error) {
		artifact, err := s.loadAnchorArtifact(ctx, tx, owner, input.Artifact)
		if err != nil {
			return nil, "", nil, err
		}
		if artifact.Kind != "doc" {
			return nil, "", nil, errorf(apicode.NotDocument, "anchors require a document artifact")
		}
		anchored, err := s.deps.Docs.MarkPlace(ctx, artifact.ID, docs.MarkSpec{Kind: kind, ID: rowID, By: actor},
			anchor.quote, anchor.place, anchor.version, anchor.occurrence)
		if err != nil {
			return nil, "", nil, quotedAnchorError(err, artifact.Name, anchor)
		}
		return s.snapshotAnchor(ctx, artifact, model.Anchor{ArtifactID: artifact.ID, MarkID: rowID}, anchored, actor)
	}
}

// quotedAnchorError is the refusal of err, which MarkPlace answered for anchor on the document
// named name: its version missing, its version or its place not holding the quote, its place
// standing twice; any other error as it is.
func quotedAnchorError(err error, name string, anchor quotedAnchor) error {
	switch {
	case errors.Is(err, docs.ErrQuoteVersionMissing):
		return errorf(apicode.VersionNotFound, "%s has no version %d", name, *anchor.version)
	case errors.Is(err, docs.ErrQuoteNotInVersion):
		return errorf(apicode.QuoteNotInVersion, "version %d of %s does not hold the quote where quoted says", *anchor.version, name)
	case errors.Is(err, pmdoc.ErrPlaceNotFound):
		return errorf(apicode.QuotePlaceNotFound, "the current text of %s holds the quote at no place quoted names", name)
	case errors.Is(err, pmdoc.ErrPlaceAmbiguous):
		return errorf(apicode.QuotePlaceAmbiguous, "%s holds the quote at more than one place quoted names", name)
	}
	return err
}
