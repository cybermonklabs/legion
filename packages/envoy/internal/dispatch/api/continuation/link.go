package continuation

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"slices"
	"strings"
)

const (
	limitKey        = "limit"
	offsetKey       = "offset"
	continuationKey = "continuation"
	pageTokenKey    = "page_token"
)

// NextTarget is the target of a page's rel="next" link: a path-absolute reference, which RFC 8288
// resolves against the request's URL. escapedPath is the request's path as it was sent
// (URL.EscapedPath), so an escaped project key stays escaped; query is the request's query as the
// decoder accepted it. The target is escapedPath, then ?, then query without offset, continuation
// and page_token, encoded by url.Values.Encode (its keys in sorted order, each key's values in
// the order sent), then page_token=token last. So a reader that follows the link sends the same
// keys, values and limit, and the token's place in place of an offset.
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

// CursorTarget is the address of a page whose next page a cursor of the list's own names rather than
// a continuation's token, as a changed_after page names its changed_through: escapedPath, then ?,
// then query without offset, continuation and page_token and with key set to value alone, encoded by
// url.Values.Encode (its keys in sorted order, each key's values in the order sent). So a reader that
// follows it reads on from value with the same filters and limit. query itself is left as it is,
// since it is the decoder's own record of the request.
func CursorTarget(escapedPath string, query url.Values, key, value string) string {
	kept := without(query, offsetKey, continuationKey, pageTokenKey)
	kept[key] = []string{value}
	return escapedPath + "?" + kept.Encode()
}

// CursorLink is the whole Link value of a page whose next page is at CursorTarget:
// `<target>; rel="next"`.
func CursorLink(escapedPath string, query url.Values, key, value string) string {
	return "<" + CursorTarget(escapedPath, query, key, value) + `>; rel="next"`
}

// FilterDigest is the digest of a list's filters, the filters column of its continuation: the
// SHA-256, in lower-case hex, of the request's query as the decoder accepted it, without limit,
// offset, continuation and page_token, encoded as NextTarget encodes it (url.Values.Encode: keys
// in sorted order, each key's values in the order sent). It covers every filter of the list and
// the response options moved and include, so a later page that sends another filter value, another
// option or one key's values in another order answers another digest, and one that sends another
// limit the same.
func FilterDigest(query url.Values) string {
	sum := sha256.Sum256([]byte(without(query, limitKey, offsetKey, continuationKey, pageTokenKey).Encode()))
	return hex.EncodeToString(sum[:])
}

func without(query url.Values, keys ...string) url.Values {
	kept := make(url.Values, len(query))
	for key, values := range query {
		if !slices.Contains(keys, key) {
			kept[key] = values
		}
	}
	return kept
}
