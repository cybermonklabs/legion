//go:build testhooks

package apitest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

func StrongETag(tag string) bool {
	return len(tag) >= 2 && !strings.HasPrefix(tag, "W/") && strings.HasPrefix(tag, `"`) && strings.HasSuffix(tag, `"`)
}

func BodyETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func WhereTheAnswerMoved(first, again []byte) string {
	at := 0
	for at < len(first) && at < len(again) && first[at] == again[at] {
		at++
	}
	if at == len(first) && at == len(again) {
		return fmt.Sprintf(", with the same %d bytes as read 1", len(first))
	}
	from := max(at-120, 0)
	return fmt.Sprintf(", its body parting from read 1's at byte %d: read 1 …%s… read 3 …%s…", at,
		first[from:min(at+60, len(first))], again[from:min(at+60, len(again))])
}
