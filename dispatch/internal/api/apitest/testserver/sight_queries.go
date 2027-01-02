//go:build testhooks

package testserver

import (
	"net/url"
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
)

func SightSends(call apitest.SightCall, option string) bool {
	key, value, _ := strings.Cut(option, "=")
	_, held, _ := strings.Cut(call.Target, "?")
	query, err := url.ParseQuery(held)
	return err == nil && query.Get(key) == value
}
