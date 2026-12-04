package continuation

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"slices"
	"strings"
)

// The query keys that page a list rather than filter it: offset and limit, the continuation the
// first page asks for, and the token of a later page.
const (
	limitKey        = "limit"
	offsetKey       = "offset"
	continuationKey = "continuation"
	pageTokenKey    = "page_token"
)

// NextTarget is the target of a page's rel="next" link (dispatch://INFRA-7641/spec, "The link"): a
// path-absolute reference, which RFC 8288 resolves against the request's URL. escapedPath is the
// request's path as it was sent (URL.EscapedPath), so an escaped project key stays escaped; query
// is the request's query as the decoder accepted it. The target is escapedPath, then ?, then query
// without offset, continuation and page_token, encoded by url.Values.Encode (its keys in sorted
// order, each key's values in the order sent), then page_token=token last. So a reader that
// follows the link sends the same keys, values and limit, and the token's place in place of an
// offset.
func NextTarget(escapedPath string, query url.Values, token string) string {
	var target strings.Builder
	target.WriteString(escapedPath)
	target.WriteByte('?')
	if kept := without(query, offsetKey, continuationKey, pageTokenKey).Encode(); kept != "" {
		target.WriteString(kept)
		target.WriteByte('&')
	}
	target.WriteString(pageTokenKey)
	target.WriteByte('=')
	target.WriteString(url.QueryEscape(token))
	return target.String()
}

// NextLink is the whole Link value of a page's next page, `<target>; rel="next"`, its target
// NextTarget's. A handler adds it with Header().Add before it writes the body, so a Link value
// another layer set stays beside it.
func NextLink(escapedPath string, query url.Values, token string) string {
	return "<" + NextTarget(escapedPath, query, token) + `>; rel="next"`
}

// CursorLink is the whole Link value of a page whose next page a cursor of the list's own names
// rather than a continuation's token (dispatch://INFRA-7641/spec, "The link"), as a changed_after
// page names its changed_through: `<target>; rel="next"`, its target escapedPath, then ?, then
// query without offset, continuation and page_token and with key set to value alone, encoded by
// url.Values.Encode (its keys in sorted order, each key's values in the order sent). So a reader
// that follows it reads on from value with the same filters and limit. query itself is left as it
// is, since it is the decoder's own record of the request.
func CursorLink(escapedPath string, query url.Values, key, value string) string {
	kept := without(query, offsetKey, continuationKey, pageTokenKey)
	kept[key] = []string{value}
	return "<" + escapedPath + "?" + kept.Encode() + `>; rel="next"`
}

// FilterDigest is the digest of a list's filters (dispatch://INFRA-7641/spec, "The filter
// digest"), the filters column of its continuation: the SHA-256, in lower-case hex, of the
// request's query as the decoder accepted it, without limit, offset, continuation and page_token,
// encoded as NextTarget encodes it (url.Values.Encode: keys in sorted order, each key's values in
// the order sent). It covers every filter of the list and the response option moved, so a later
// page that sends another filter value, another option or one key's values in another order
// answers another digest, and one that sends another limit the same.
func FilterDigest(query url.Values) string {
	sum := sha256.Sum256([]byte(without(query, limitKey, offsetKey, continuationKey, pageTokenKey).Encode()))
	return hex.EncodeToString(sum[:])
}

// without is query less the keys named, sharing query's value slices; query itself is left as it
// is, since it is the decoder's own record of the request.
func without(query url.Values, keys ...string) url.Values {
	kept := make(url.Values, len(query))
	for key, values := range query {
		if !slices.Contains(keys, key) {
			kept[key] = values
		}
	}
	return kept
}
