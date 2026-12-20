// Package continuation is what a continued list of Dispatch's /api/v2 issue lists is made of
// (dispatch://INFRA-7641/spec R1): GET /api/v2/issues and GET /api/v2/projects/{key}/issues sent
// with continuation=true keep the keys of their whole filtered list, as their first page read it,
// in the tables issue_continuations and issue_continuation_keys, and each later page reads its own
// part of that list by the page_token of the rel="next" link the page before it answered.
//
// The package holds the page token's codec (Token, DecodeToken), the statements a later page
// reads the tables with (HeaderStatement, KeyRowsStatement), and the chunk size and the life of a
// continuation, which more than the server reads: the built-server test of cmd/dispatch decodes
// the tokens a server answers and encodes changed ones, and the load client of loadtest pages at
// the chunk size within a continuation's life and measures those statements, so neither imports
// internal/dispatch/api. Beside them it holds what only the api package reads: the link of a later
// page (NextTarget, NextLink), the filter digest (FilterDigest), which encodes the same query the
// link does, and CursorLink, the link of a list that keeps a cursor of its own (changed_after),
// which leaves out the paging keys NextTarget leaves out.
package continuation

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	// ChunkSize is how many keys one row of issue_continuation_keys holds: chunk n holds the keys
	// at the places from ChunkSize*n to ChunkSize*n + ChunkSize - 1. A page holds at most
	// contracts.MaxIssuePageLimit keys, no more than ChunkSize, so it reads at most two rows,
	// whatever its place, and the bytes it reads do not grow with the place.
	ChunkSize = 1000
	// Life is how long a continuation lives: its expires_at is its first page's transaction time,
	// now() on the database's clock, plus Life. A reader that reads the largest list at ten times
	// today's data page after page, at the largest limit, reads it in about a quarter of that
	// (dispatch://INFRA-7641/spec, "Expiry").
	Life = 15 * time.Minute
)

// A chunk smaller than the largest page would let a page read three rows: the constant overflows.
const _ = uint(ChunkSize - contracts.MaxIssuePageLimit)

const (
	// tokenVersion is the first byte of every token this package writes, the one version
	// DecodeToken reads.
	tokenVersion = 1
	// tokenSize is a token's bytes: the version, the 16-byte id, the 4-byte place and the 8-byte
	// expiry.
	tokenSize = 1 + 16 + 4 + 8
)

// tokenEncoding is the encoding of a token's text: base64url with no padding, strict, so the 2 bits
// of the last character that no byte holds are 0 and each token has one text.
var tokenEncoding = base64.RawURLEncoding.Strict()

// tokenTextSize is the length of a token's text, 39 characters.
var tokenTextSize = tokenEncoding.EncodedLen(tokenSize)

// Token is what a page_token names (dispatch://INFRA-7641/spec, "The token"): a continuation and a
// place in its kept list. It carries no signature and no encryption: the continuation's row binds
// its owner, route, path and filters, so a changed place reads only another part of the caller's
// own list, and a changed expiry is refused while the row stands.
type Token struct {
	// ID is the continuation's random 128-bit id, its issue_continuations row's id.
	ID uuid.UUID
	// Place is the place in the kept list of the first key of the page the token reads: the count
	// of keys the pages before it answered.
	Place uint32
	// Expires is the continuation's expires_at, which a later page compares with the database's
	// now() before it reads the row, so a token whose row the sweep has deleted still answers that
	// its list has expired. The token keeps it to the microsecond, as the column holds it.
	Expires time.Time
}

// ErrTokenInvalid is DecodeToken's one refusal: the text is not a token this package writes.
var ErrTokenInvalid = errors.New("continuation: the page token is no token a page of this list answered")

// Encode is the token's text: the base64url, with no padding, of its 29 bytes, the version byte 1,
// the id, the place as a 4-byte unsigned big-endian integer and the expiry as an 8-byte big-endian
// count of Unix microseconds. Its 39 characters are those of base64url alone, so the text goes
// into a query unescaped.
func (t Token) Encode() string {
	var raw [tokenSize]byte
	raw[0] = tokenVersion
	copy(raw[1:17], t.ID[:])
	binary.BigEndian.PutUint32(raw[17:21], t.Place)
	binary.BigEndian.PutUint64(raw[21:29], uint64(t.Expires.UnixMicro()))
	return tokenEncoding.EncodeToString(raw[:])
}

// DecodeToken reads the token text names, which Encode wrote, and refuses with ErrTokenInvalid,
// and the zero Token, every other text: one that is not base64url, padded, of other than 29
// bytes, or whose version byte is not 1. The expiry it answers is in UTC.
func DecodeToken(text string) (Token, error) {
	// base64 skips a line break in its input, so only a text of the token's own length can be
	// the text Encode wrote.
	if len(text) != tokenTextSize {
		return Token{}, ErrTokenInvalid
	}
	raw, err := tokenEncoding.DecodeString(text)
	if err != nil || len(raw) != tokenSize || raw[0] != tokenVersion {
		return Token{}, ErrTokenInvalid
	}
	return Token{
		ID:      uuid.UUID(raw[1:17]),
		Place:   binary.BigEndian.Uint32(raw[17:21]),
		Expires: time.UnixMicro(int64(binary.BigEndian.Uint64(raw[21:29]))).UTC(),
	}, nil
}
