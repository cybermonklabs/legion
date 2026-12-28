package main

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// rewrite answers the request as this side sends it: each id the recorder's own server made, in
// its target, its headers and its body, replaced by the id this side's server made in its place, as
// the answers to the same earlier request showed (learn).
func (s *sideServers) rewrite(request sidebyside.Request) sidebyside.Request {
	if len(s.ids) == 0 {
		return request
	}
	request.Target = s.rewriteText(request.Target)
	header := http.Header{}
	for name, values := range request.Header {
		for _, value := range values {
			header.Add(name, s.rewriteText(value))
		}
	}
	request.Header = header
	if request.Body != nil {
		request.Body = []byte(s.rewriteText(string(request.Body)))
	}
	return request
}

func (s *sideServers) rewriteText(text string) string {
	return generated.ReplaceAllStringFunc(text, func(found string) string {
		if mapped, ok := s.ids[found]; ok {
			return mapped
		}
		return found
	})
}

// learn reads, from the recorder's answer to a request and this side's answer to it, each id this
// side made in place of one the recorder made, where it first appears.
func (s *sideServers) learn(recorded *sidebyside.Answer, got answer) {
	if recorded == nil {
		return
	}
	for name, values := range recorded.Header {
		if theirs, ok := got.Header[name]; ok && len(theirs) == len(values) {
			for k := range values {
				s.learnText(values[k], theirs[k])
			}
		}
	}
	mine, merr := decodeJSON(recorded.Body)
	theirs, terr := decodeJSON(got.Body)
	if merr != nil || terr != nil {
		s.learnText(string(recorded.Body), string(got.Body))
		return
	}
	s.learnValue(mine, theirs)
}

func (s *sideServers) learnValue(recorded, got any) {
	switch r := recorded.(type) {
	case map[string]any:
		if g, ok := got.(map[string]any); ok {
			for key, value := range r {
				if theirs, ok := g[key]; ok {
					s.learnValue(value, theirs)
				}
			}
		}
	case []any:
		if g, ok := got.([]any); ok && len(g) == len(r) {
			for k := range r {
				s.learnValue(r[k], g[k])
			}
		}
	case string:
		if g, ok := got.(string); ok {
			s.learnText(r, g)
		}
	}
}

func (s *sideServers) learnText(recorded, got string) {
	if recorded == got {
		return
	}
	mine, theirs := segments(recorded), segments(got)
	if len(mine) != len(theirs) {
		return
	}
	for k := range mine {
		if mine[k].kind != "id" || theirs[k].kind != "id" || mine[k].text == theirs[k].text {
			continue
		}
		if _, known := s.ids[mine[k].text]; !known {
			s.ids[mine[k].text] = theirs[k].text
		}
	}
}
