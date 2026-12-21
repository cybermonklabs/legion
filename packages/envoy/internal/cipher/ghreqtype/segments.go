package ghreqtype

import (
	"errors"
	"net/url"
	"slices"
	"strings"
)

// Segments splits the escaped URL path before decoding, so an encoded slash stays inside its parameter.
func Segments(rawPath string) ([]string, error) {
	if !strings.HasPrefix(rawPath, "/") || strings.ContainsAny(rawPath, "?#\\") {
		return nil, errPath
	}
	segments := strings.Split(rawPath[1:], "/")
	for i, raw := range segments {
		segment, err := url.PathUnescape(raw)
		if err != nil || strings.Contains(segment, `\`) || hasEscape(segment) {
			return nil, errPath
		}
		for part := range strings.SplitSeq(segment, "/") {
			// A server can strip path parameters before resolving dot segments.
			before, _, _ := strings.Cut(part, ";")
			if part == "" || before == "." || before == ".." {
				return nil, errPath
			}
		}
		segments[i] = segment
	}
	return segments, nil
}

var errPath = errors.New("invalid escaped GitHub request path")

func slashParameter(name string) (slash, tail bool) {
	switch name {
	case "ref", "branch", "basehead", "tag", "path", "dir":
		return true, true
	case "environment_name":
		// GitHub requires slashes in environment names to be percent-encoded.
		return true, false
	default:
		return false, false
	}
}

// MatchSegments reports the table endpoint for segments returned by Segments.
func MatchSegments(method string, segments []string) (Endpoint, bool) {
	endpoint, ok := upstream.matchSegments(method, segments)
	endpoint.RequestType = slices.Clone(endpoint.RequestType)
	return endpoint, ok
}

// OfSegments reports the table permissions for segments returned by Segments.
func OfSegments(method string, segments []string) (RequestType, bool) {
	endpoint, ok := MatchSegments(method, segments)
	return endpoint.RequestType, ok
}
