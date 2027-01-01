package core

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
)

// AnswerReaders are the rows that a server serves, each by the address that a request key covers and by the form of
// its answer. A row names its form in AnswerForm, in lower-case letters, digits and hyphens, and the empty word is the
// form of each row that names none. An answer kept under a key is read by a row of its own address and form alone.
type AnswerReaders map[answerReader]*ApiRoute

type answerReader struct{ method, pattern, form string }

// AnswerReadersOf are the readers that routes hold. Of two rows with one address and one form the first reads.
func AnswerReadersOf(routes []ApiRoute) AnswerReaders {
	readers := AnswerReaders{}
	for route := range AnsweringRoutes(routes) {
		reader := readerOf(*route, route.AnswerForm)
		if _, held := readers[reader]; !held {
			readers[reader] = route
		}
	}
	return readers
}

// Of is the row that reads an answer of form, kept at the address of route.
func (readers AnswerReaders) Of(route ApiRoute, form string) (reader *ApiRoute, served bool) {
	reader, served = readers[readerOf(route, form)]
	return reader, served
}

func readerOf(route ApiRoute, form string) answerReader {
	method, pattern := route.KeyedAddress()
	return answerReader{method: method, pattern: pattern, form: form}
}

var answerFormWord = regexp.MustCompile(`^[a-z0-9-]*$`)

// AnswerFormFaults says which of routes, and of the entries of their cases, state an AnswerForm that is no word, or one
// beside a record of their own from which they answer a repeat and which holds no form.
func AnswerFormFaults(routes []ApiRoute) []string {
	var faults []string
	for route := range AnsweringRoutes(routes) {
		switch {
		case !answerFormWord.MatchString(route.AnswerForm):
			faults = append(faults, fmt.Sprintf("%s %s: %q is no word of lower-case letters, digits and hyphens", route.Method, route.Pattern, route.AnswerForm))
		case route.AnswerForm != "" && route.Recovery.Keyed.ReplayBeforeClaim != nil:
			faults = append(faults, fmt.Sprintf("%s %s: it states %q and answers a repeat from a record of its own, which holds no form", route.Method, route.Pattern, route.AnswerForm))
		}
	}
	return faults
}

// RequestReadBy is r as row reads it: each rule that goes by the mounted route then goes by row.
func RequestReadBy(r *http.Request, row *ApiRoute) *http.Request {
	served, mounted := r.Context().Value(MountKey{}).(*Mount)
	if !mounted {
		return r
	}
	read := *served
	read.Route = row
	return r.WithContext(context.WithValue(r.Context(), MountKey{}, &read))
}

type rowAnswerer interface{ AnswerAs(row ApiRoute) }

// AnswerAs tells the layer around w that cuts an answer by its row that the answer is one of row.
func AnswerAs(w http.ResponseWriter, row ApiRoute) {
	if layer, found := layerWithin[rowAnswerer](w); found {
		layer.AnswerAs(row)
	}
}

func layerWithin[T any](w http.ResponseWriter) (layer T, found bool) {
	for {
		if layer, found = w.(T); found {
			return layer, true
		}
		wrapper, wraps := w.(interface{ Unwrap() http.ResponseWriter })
		if !wraps {
			return layer, false
		}
		w = wrapper.Unwrap()
	}
}
