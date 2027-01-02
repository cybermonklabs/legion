//go:build testhooks

package apitest

import (
	"net/url"
)

func ReferenceReadsOf(reads ...string) string {
	return "/api/v2/reference-reads?" + url.Values{"read": reads}.Encode()
}
