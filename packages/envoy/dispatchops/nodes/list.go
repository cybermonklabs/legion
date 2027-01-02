package nodes

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Paging is the order of the list: the newest node first, then the nodes that have no time, and behind all of
// them an address that names nothing, for which the second column is 1. The last column is a
// node's place among the addresses of ref, since two of them can name one node. Both are 0 in every other form
// of the list.
var Paging = resource.PagedBy(keyset.Order{
	Name:  "created",
	Fixed: true,
	Columns: []keyset.Column{
		{SQL: "created_at", Type: keyset.Time, Descending: true, Empty: keyset.EmptyAlwaysLast},
		{SQL: "0::bigint", Type: keyset.Integer},
		{SQL: "kind", Type: keyset.Text},
		{SQL: "id", Type: keyset.Text, Descending: true},
		{SQL: "0::bigint", Type: keyset.Integer},
	},
})

// PlaceOf is the place in Paging of the node id of kind, made at created, or nil where its record names no
// time. nothing says that an address names no node, whose place holds no time then, and at is the place among
// the addresses of ref.
func PlaceOf(created *time.Time, nothing bool, kind, id string, at int64) keyset.Place {
	var made keyset.Value
	if created != nil && !nothing {
		made = keyset.IntegerValue(created.UnixMicro())
	}
	var behind int64
	if nothing {
		behind = 1
	}
	return keyset.Place{made, keyset.IntegerValue(behind), keyset.TextValue(kind), keyset.TextValue(id), keyset.IntegerValue(at)}
}

// ListInput asks for nodes in one of four ways: by ref, by issue, by on or by person. The handler refuses
// a request that names none of them or more than one.
type ListInput struct {
	routing.Chain
	resource.TokenPage
	Ref     []string `query:"ref,explode" doc:"The dispatch:// address of each node to read, at most 200. An address that names nothing is listed with the state gone. A decision comes without the object decision."`
	Issue   string   `query:"issue" doc:"The key of an issue: lists its nodes of the one kind, or the one state, that the request names beside it."`
	Kind    string   `query:"kind" enum:"constraint,decision,risk,finding,lens" doc:"With issue alone."`
	State   string   `query:"state" enum:"proposed" doc:"With issue alone: its nodes of every kind that wait to be settled."`
	View    string   `query:"view" enum:"spec-marks" doc:"With kind=decision alone: the decisions that shaped a block of the issue's spec."`
	On      string   `query:"on" doc:"The dispatch:// address of a node: lists the lenses that stand on it."`
	Person  string   `query:"person" doc:"The login of a person: lists what they wrote, and what reached a session of theirs. Needs the person scope."`
	Project []string `query:"project,explode" doc:"With person alone: keeps the nodes of these projects."`
	Include []string `query:"include" enum:"made_by" doc:"made_by adds to each node the member made_by: who wrote it, whole."`
	Offset  int      `query:"offset" minimum:"0" doc:"With person alone, and without page_token: how many nodes to pass over. Send the address in next instead."`
}
