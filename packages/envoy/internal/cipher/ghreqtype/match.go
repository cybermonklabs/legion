package ghreqtype

import (
	"cmp"
	"slices"
	"strings"
)

type route struct {
	endpoint Endpoint
	segments []string
	literals int
	tail     bool
}

func compile(e Endpoint) route {
	r := route{segments: strings.Split(strings.TrimPrefix(e.Template, "/"), "/"), endpoint: e}
	for i, segment := range r.segments {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			if i == len(r.segments)-1 {
				switch segment {
				case "{path}", "{ref}", "{branch}", "{tag}", "{file_path}":
					r.tail = true
				}
			}
			r.segments[i] = ""
		} else {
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
	for i, literal := range r.segments {
		if literal != "" && literal != path[i] {
			return false
		}
	}
	return true
}

func (t table) match(method, path string) (Endpoint, bool) {
	routes := t.byMethod[method]
	if len(routes) == 0 || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\") || hasEscape(path) {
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
