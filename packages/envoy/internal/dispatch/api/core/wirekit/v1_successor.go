package wirekit

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
)

type SuccessorValues struct {
	Values map[string][]string `json:"-" dispatch:"private"`
}

type SuccessorValuesKey struct{}

func SuccessorValue(r *http.Request, name, value string) {
	holder, held := r.Context().Value(SuccessorValuesKey{}).(*SuccessorValues)
	if !held {
		return
	}
	if holder.Values == nil {
		holder.Values = map[string][]string{}
	}
	if !slices.Contains(holder.Values[name], value) {
		holder.Values[name] = append(holder.Values[name], value)
	}
}

const StoredSuccessorValue = "successor value "

func RecordStoredSuccessorValues(r *http.Request, values map[string][]string) {
	for name, recorded := range values {
		for _, value := range recorded {
			SuccessorValue(r, name, value)
		}
	}
}

const SuccessorRel = `; rel="successor-version"`

type linkSource int

const (
	fromText linkSource = iota
	FromPath
	FromQuery
	FromHandler
)

type LinkPart struct {
	Source  linkSource `json:"-" dispatch:"private"`
	Text    string     `json:"-" dispatch:"private"`
	InQuery bool       `json:"-" dispatch:"private"`
}

type SuccessorLink struct {
	Path, Query []LinkPart `json:"-" dispatch:"private"`
	Resolves    string     `json:"-" dispatch:"private"`
	Unfilled    string     `json:"-" dispatch:"private"`
	None        string     `json:"-" dispatch:"private"`

	Threads *SuccessorLink `json:"-" dispatch:"private"`
}

func (link *SuccessorLink) Values(r *http.Request, recorded map[string][]string, status int) []string {
	if link.Threads != nil && r.URL.Query().Get("order") == "activity" {
		return link.Threads.Values(r, recorded, status)
	}
	if link.Resolves == "" {
		if filled, ok := link.fill(r, ""); ok {
			return []string{filled}
		}
		return link.unfilledFor(status)
	}
	resolved := recorded[link.Resolves]
	if len(resolved) == 0 {
		return link.unfilledFor(status)
	}
	links := make([]string, 0, len(resolved))
	for _, value := range resolved {
		filled, ok := link.fill(r, value)
		if !ok {
			return link.unfilledFor(status)
		}
		links = append(links, filled)
	}
	return links
}

func (link *SuccessorLink) unfilledFor(status int) []string {
	if link.None != "" && status < http.StatusBadRequest {
		return []string{link.None}
	}
	return []string{link.Unfilled}
}

func (link *SuccessorLink) fill(r *http.Request, resolved string) (string, bool) {
	var text strings.Builder
	text.WriteString("</api/v2")
	if !writeParts(&text, link.Path, r, resolved) {
		return "", false
	}
	if len(link.Query) > 0 {
		text.WriteByte('?')
		if !writeParts(&text, link.Query, r, resolved) {
			return "", false
		}
	}
	text.WriteString(">" + SuccessorRel)
	return text.String(), true
}

func writeParts(text *strings.Builder, parts []LinkPart, r *http.Request, resolved string) bool {
	for _, part := range parts {
		var value string
		switch part.Source {
		case fromText:
			text.WriteString(part.Text)
			continue
		case FromPath:
			value = r.PathValue(part.Text)
		case FromQuery:
			value = r.URL.Query().Get(part.Text)
		case FromHandler:
			value = resolved
		}
		if value == "" {
			return false
		}
		if part.InQuery {
			text.WriteString(url.QueryEscape(value))
		} else {
			text.WriteString(url.PathEscape(value))
		}
	}
	return true
}
