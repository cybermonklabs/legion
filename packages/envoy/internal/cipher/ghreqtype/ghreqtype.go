// Package ghreqtype classifies REST requests by GitHub App installation-token permissions.
package ghreqtype

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"slices"
	"strings"
)

//go:embed data/server-to-server-permissions.json
var permissionsJSON []byte

//go:embed data/SOURCE.md
var source string

// RequestType is a sorted set of permission:access entries.
type RequestType []string

// Endpoint is one method and path template from the installation-token table.
type Endpoint struct {
	Method      string
	Template    string
	RequestType RequestType
}

var upstream = load(permissionsJSON)

type table struct {
	endpoints []Endpoint
	byMethod  map[string][]route
}

func load(data []byte) table {
	var raw map[string]struct {
		Permissions []struct {
			Method       string `json:"verb"`
			Template     string `json:"requestPath"`
			Access       string `json:"access"`
			Installation bool   `json:"server-to-server"`
		}
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		panic("decode embedded GitHub permission table: " + err.Error())
	}
	t := table{byMethod: make(map[string][]route)}
	type routeID struct{ method, template string }
	entries := make(map[routeID]RequestType)
	for permission, group := range raw {
		for _, row := range group.Permissions {
			if !row.Installation {
				continue
			}
			id := routeID{strings.ToUpper(row.Method), row.Template}
			entries[id] = append(entries[id], permission+":"+row.Access)
		}
	}
	if len(entries) == 0 {
		panic("embedded GitHub permission table contains no installation-token endpoints")
	}
	t.endpoints = make([]Endpoint, 0, len(entries))
	for id, permissions := range entries {
		slices.Sort(permissions)
		e := Endpoint{Method: id.method, Template: id.template, RequestType: slices.Compact(permissions)}
		t.endpoints = append(t.endpoints, e)
		t.byMethod[e.Method] = append(t.byMethod[e.Method], compile(e))
	}
	slices.SortFunc(t.endpoints, func(a, b Endpoint) int {
		return cmp.Or(cmp.Compare(a.Template, b.Template), cmp.Compare(a.Method, b.Method))
	})
	for _, routes := range t.byMethod {
		slices.SortFunc(routes, func(a, b route) int {
			return cmp.Or(compareRank(a, b), cmp.Compare(a.endpoint.Template, b.endpoint.Template))
		})
	}
	return t
}

// Of reports the permissions for an uppercase method and canonical path.
// The transport must canonicalize the request first; this package does not rewrite paths.
func Of(method, path string) (RequestType, bool) {
	e, ok := Match(method, path)
	return e.RequestType, ok
}

// Match reports the endpoint for an uppercase method and canonical path.
// If equally specific templates have the same permissions, it returns the first by template.
func Match(method, path string) (Endpoint, bool) {
	e, ok := upstream.match(method, path)
	e.RequestType = slices.Clone(e.RequestType)
	return e, ok
}

// Endpoints returns the table's installation-token endpoints, sorted by template then method.
func Endpoints() []Endpoint {
	out := slices.Clone(upstream.endpoints)
	for i := range out {
		out[i].RequestType = slices.Clone(out[i].RequestType)
	}
	return out
}
