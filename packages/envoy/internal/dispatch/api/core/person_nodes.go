package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

var PersonNodeProof = `t.to_kind = '` + graphstore.KindPerson + `' and t.to_id = $1
			  and t.kind = '` + graphstore.TupleAliasOf + `' and t.from_kind = '` + graphstore.KindSession + `'`

var PersonNodeKindsBesideComments = append([]string{graphstore.KindInteraction}, refs.StandingKinds()...)

const InAskedProjects = `(cardinality($5::text[]) = 0 or %s = any($5::text[]))`
