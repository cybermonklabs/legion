package requestkit

import (
	"bufio"
	"context"
	"io"
	"maps"
	"net"
	"net/http"

	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func withSuccessorValues(r *http.Request, headers http.Header) http.Header {
	holder, held := r.Context().Value(core.SuccessorValuesKey{}).(*core.SuccessorValues)
	if !held || len(holder.Values) == 0 {
		return headers
	}
	stored := make(http.Header, len(headers)+len(holder.Values))
	maps.Copy(stored, headers)
	for name, values := range holder.Values {
		stored[core.StoredSuccessorValue+name] = values
	}
	return stored
}

func TakeSuccessorValues(stored http.Header) map[string][]string {
	var values map[string][]string
	for key, recorded := range stored {
		name, kept := strings.CutPrefix(key, core.StoredSuccessorValue)
		if !kept || key == storedFilePickerUpload {
			continue
		}
		if values == nil {
			values = map[string][]string{}
		}
		values[name] = recorded
		delete(stored, key)
	}
	return values
}

func newSuccessorLink(route core.ApiRoute) *core.SuccessorLink {
	next := route.Successor
	if next.Method == "" {
		return &core.SuccessorLink{Unfilled: "</api/v2>" + core.SuccessorRel}
	}
	carried := routing.PatternWildcards(route.Pattern)
	link := &core.SuccessorLink{Unfilled: "</api/v2>" + core.SuccessorRel + `; title="` + next.Method + " /api/v2" + next.Pattern + `"`}
	if next.None != "" {
		link.None = "</api/v2" + next.None + ">" + core.SuccessorRel
	}
	if next.Threads != "" {
		threads := route
		threads.Successor = core.SuccessorIs(next.Method, next.Threads)
		link.Threads = newSuccessorLink(threads)
	}
	fromRequest := func(inQuery bool) func(string) []core.LinkPart {
		return func(name string) []core.LinkPart {
			if slices.Contains(carried, name) {
				return []core.LinkPart{{Source: core.FromPath, Text: name, InQuery: inQuery}}
			}
			return []core.LinkPart{{Source: core.FromQuery, Text: name, InQuery: inQuery}}
		}
	}
	link.Path = templateParts(next.Pattern, func(name string) []core.LinkPart {
		if binding, bound := next.Path[name]; bound {
			return templateParts(binding, fromRequest(false))
		}
		if slices.Contains(carried, name) {
			return []core.LinkPart{{Source: core.FromPath, Text: name}}
		}
		link.Resolves = name
		return []core.LinkPart{{Source: core.FromHandler, Text: name}}
	})
	link.Query = templateParts(next.Query, fromRequest(true))
	return link
}

func templateParts(template string, value func(name string) []core.LinkPart) []core.LinkPart {
	var parts []core.LinkPart
	for template != "" {
		text, rest, found := strings.Cut(template, "{")
		if text != "" {
			parts = append(parts, core.LinkPart{Text: text})
		}
		if !found {
			break
		}
		name, after, _ := strings.Cut(rest, "}")
		parts = append(parts, value(name)...)
		template = after
	}
	return parts
}

func LinkSuccessor(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	link := newSuccessorLink(route)
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &successorWriter{ResponseWriter: w, link: link, request: r}
		if link.Resolves != "" {
			r = r.WithContext(context.WithValue(r.Context(), core.SuccessorValuesKey{}, &answer.recorded))
		}
		defer answer.setLink(http.StatusInternalServerError)
		handler(answer, r)
		answer.setLink(http.StatusOK)
	}
}

type successorWriter struct {
	http.ResponseWriter
	link     *core.SuccessorLink
	request  *http.Request
	recorded core.SuccessorValues
	linked   bool
}

func (w *successorWriter) setLink(status int) {
	if w.linked {
		return
	}
	w.linked = true
	w.Header()["Link"] = w.link.Values(w.request, w.recorded.Values, status)
}

func (w *successorWriter) WriteHeader(status int) {
	if status >= http.StatusOK {
		w.setLink(status)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *successorWriter) Write(body []byte) (int, error) {
	w.setLink(http.StatusOK)
	return w.ResponseWriter.Write(body)
}

func (w *successorWriter) ReadFrom(body io.Reader) (int64, error) {
	w.setLink(http.StatusOK)
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(w.ResponseWriter, body)
}

// FlushError sets the Link and flushes the inner writer, returning its error so
// http.ResponseController.Flush sees failures through this outermost /api/v1 layer.
func (w *successorWriter) FlushError() error {
	w.setLink(http.StatusOK)
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *successorWriter) Flush() {
	_ = w.FlushError()
}

func (w *successorWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	w.linked = true
	return hijacker.Hijack()
}

func (w *successorWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
