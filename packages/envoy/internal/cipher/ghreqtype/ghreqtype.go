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
	byMethod map[string][]route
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
	for id, permissions := range entries {
		slices.Sort(permissions)
		e := Endpoint{Method: id.method, Template: id.template, RequestType: slices.Compact(permissions)}
		t.byMethod[e.Method] = append(t.byMethod[e.Method], compile(e))
	}
	for _, routes := range t.byMethod {
		slices.SortFunc(routes, func(a, b route) int {
			return cmp.Or(compareRank(a, b), cmp.Compare(a.endpoint.Template, b.endpoint.Template))
		})
	}
	return t
}
