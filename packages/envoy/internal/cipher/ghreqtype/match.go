package ghreqtype

import (
	"cmp"
	"slices"
	"strings"
)

type slot struct {
	literal string
	slash   bool
}

type route struct {
	endpoint Endpoint
	segments []slot
	literals int
	tail     bool
}

func compile(e Endpoint) route {
	parts := strings.Split(strings.TrimPrefix(e.Template, "/"), "/")
	r := route{segments: make([]slot, len(parts)), endpoint: e}
	for i, segment := range parts {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			slash, tail := slashParameter(segment[1 : len(segment)-1])
			r.segments[i].slash = slash
			r.tail = i == len(parts)-1 && tail
		} else {
			r.segments[i].literal = segment
			r.literals++
		}
	}
	return r
}

func compareRank(a, b route) int {
	if rank := cmp.Compare(b.literals, a.literals); rank != 0 {
		return rank
	}
	if a.tail == b.tail {
		return 0
	}
	if a.tail {
		return 1
	}
	return -1
}

func (r route) matches(path []string) bool {
	if len(path) < len(r.segments) || (len(path) != len(r.segments) && !r.tail) {
		return false
	}
	for i, s := range r.segments {
		if s.literal != "" {
			if s.literal != path[i] {
				return false
			}
		} else if !s.slash && strings.Contains(path[i], "/") {
			return false
		}
	}
	return true
}

func (t table) match(method, path string) (Endpoint, bool) {
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\") || hasEscape(path) {
		return Endpoint{}, false
	}
	var storage [16]string
	segments := storage[:0]
	for s := range strings.SplitSeq(path[1:], "/") {
		if s == "" || s == "." || s == ".." {
			return Endpoint{}, false
		}
		segments = append(segments, s)
	}
	return t.matchSegments(method, segments)
}

func (t table) matchSegments(method string, segments []string) (Endpoint, bool) {
	routes := t.byMethod[method]

	var best *route
	for i := range routes {
		r := &routes[i]
		if best != nil && compareRank(*best, *r) != 0 {
			break
		}
		if !r.matches(segments) {
			continue
		}
		if best == nil {
			best = r
		} else if !slices.Equal(best.endpoint.RequestType, r.endpoint.RequestType) {
			// An ambiguous path cannot pick one of two different permission sets.
			return Endpoint{}, false
		}
	}
	if best == nil {
		return Endpoint{}, false
	}
	return best.endpoint, true
}

func hasEscape(path string) bool {
	for i := 0; i+2 < len(path); i++ {
		if path[i] == '%' && hexDigit(path[i+1]) && hexDigit(path[i+2]) {
			return true
		}
	}
	return false
}

func hexDigit(b byte) bool {
	return '0' <= b && b <= '9' || 'a' <= b|0x20 && b|0x20 <= 'f'
}
