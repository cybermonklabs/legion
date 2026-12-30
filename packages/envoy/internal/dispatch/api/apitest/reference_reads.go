//go:build testhooks

package apitest

import (
	"net/url"
)

func ReferenceReadsOf(version string, reads ...string) string {
	return "/api/" + version + "/reference-reads?" + url.Values{"read": reads}.Encode()
}
