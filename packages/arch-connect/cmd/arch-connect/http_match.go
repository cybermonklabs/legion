package main

import (
	"strings"
)

type routeShape struct {
	method   string
	segments []string
	subtree  bool
}

func shapeOf(method, pattern string) (routeShape, bool) {
	if method == "" {
		method = "*"
	}
	if !strings.HasPrefix(pattern, "/") {
		i := strings.Index(pattern, "/")
		if i < 0 {
			return routeShape{}, false
		}
		pattern = pattern[i:]
	}
	s := routeShape{method: method}
	parts := strings.Split(pattern[1:], "/")
	last := len(parts) - 1
	for i, p := range parts {
		switch {
		case p == "{$}" && i == last:
			s.segments = append(s.segments, "")
			return s, true
		case i == last && p == "" && i > 0, i == last && p == "" && len(parts) == 1:
			s.subtree = true
		case strings.HasPrefix(p, "{") && strings.HasSuffix(p, "...}"):
			s.segments = append(s.segments, "{x...}")
		case strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}"):
			s.segments = append(s.segments, "{x}")
		default:
			s.segments = append(s.segments, p)
		}
	}
	return s, true
}

func (s routeShape) path() string {
	p := "/" + strings.Join(s.segments, "/")
	if s.subtree && len(s.segments) > 0 {
		p += "/"
	}
	return p
}

func (s routeShape) name() string { return s.method + " " + s.path() }

func (s routeShape) pattern() bool {
	for _, seg := range s.segments {
		if strings.HasPrefix(seg, "{x") {
			return true
		}
	}
	return s.subtree
}

func (s routeShape) open() bool {
	return s.subtree || len(s.segments) > 0 && s.segments[len(s.segments)-1] == "{x...}"
}

func (s routeShape) serves(method string, segments []string) bool {
	if s.method != "*" && method != "*" && s.method != method && !(s.method == "GET" && method == "HEAD") {
		return false
	}
	for i, seg := range s.segments {
		if seg == "{x...}" {
			return len(segments) > i
		}
		if i >= len(segments) {
			return false
		}
		switch seg {
		case "{x}":
			if segments[i] == "" {
				return false
			}
		default:
			if segments[i] != seg {
				return false
			}
		}
	}
	if s.subtree {
		return len(segments) > len(s.segments)
	}
	return len(segments) == len(s.segments)
}

func (s routeShape) within(t routeShape) bool {
	if t.method != "*" && t.method != s.method {
		return false
	}
	sample := append([]string{}, s.segments...)
	for i, seg := range sample {
		if seg == "{x...}" {
			sample[i] = "{x}"
		}
	}
	if s.subtree {
		sample = append(sample, "{x}")
	}
	if !t.serves(s.method, sample) {
		return false
	}
	return !s.open() || t.open()
}

func (s routeShape) fallbackFor(segments []string) bool {
	if !s.subtree || len(segments) < len(s.segments) {
		return false
	}
	for _, seg := range segments[len(s.segments):] {
		if seg != "{x}" {
			return true
		}
	}
	return false
}

func (s routeShape) moreSpecific(t routeShape) bool {
	return s.within(t) && !t.within(s)
}
