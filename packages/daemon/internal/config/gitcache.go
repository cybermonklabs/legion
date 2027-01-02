package config

import (
	"strconv"
	"strings"
)

// GitCacheAddress checks address as the https address of a git cache: https:// in lowercase, a host of
// letters, digits, . and - with an optional :port, and path segments of A-Z a-z 0-9 - . _ ~ alone. It
// returns the address's path ("" for none).
func GitCacheAddress(address string) (path string, ok bool) {
	rest, ok := strings.CutPrefix(address, "https://")
	if !ok {
		return "", false
	}
	authority, segments, hasPath := strings.Cut(rest, "/")
	host, port, hasPort := strings.Cut(authority, ":")
	if host == "" || !onlyOf(host, func(c rune) bool { return isASCIIAlnum(c) || c == '.' || c == '-' }) {
		return "", false
	}
	if hasPort {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return "", false
		}
	}
	if !hasPath {
		return "", true
	}
	for _, segment := range strings.Split(segments, "/") {
		if segment == "" || !onlyOf(segment, func(c rune) bool { return isASCIIAlnum(c) || strings.ContainsRune("-._~", c) }) {
			return "", false
		}
	}
	return "/" + segments, true
}

func onlyOf(s string, allowed func(rune) bool) bool {
	for _, c := range s {
		if !allowed(c) {
			return false
		}
	}
	return true
}

func isASCIIAlnum(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
