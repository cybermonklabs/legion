//go:build testhooks

package apitest

import "net/url"

func NodePath(address, route string) string {
	return "/nodes/" + url.PathEscape(address) + "/" + route
}
