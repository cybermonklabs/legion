//go:build testhooks

package apitest

import (
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func DeleteCheckPage(capable bool, count string) url.Values {
	page := url.Values{"schema_version": {"18"}, "schema_creatable": {"16"}}
	if capable {
		page.Set("schema_version", strconv.Itoa(pmdoc.SchemaVersion()))
		page.Set("schema_creatable", strconv.Itoa(pmdoc.SchemaCreatable()))
		page.Set("web_capabilities", "document-delete")
	}
	if count != "" {
		page.Set("delete_count", count)
	}
	return page
}
