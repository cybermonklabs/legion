package gcp

import (
	"net/url"
	"strings"
)

func urlCarriesExtras(raw string, u *url.URL) bool {
	return u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#")
}
