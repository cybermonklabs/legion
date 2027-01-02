package sightkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"

	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

var PersonNodeProof = `t.to_kind = '` + graphstore.KindPerson + `' and t.to_id = $1
			  and t.kind = '` + graphstore.TupleAliasOf + `' and t.from_kind = '` + graphstore.KindSession + `'`

var PersonNodeKindsBesideComments = append([]string{graphstore.KindInteraction}, refs.StandingKinds()...)

const InAskedProjects = `(cardinality($5::text[]) = 0 or %s = any($5::text[]))`
