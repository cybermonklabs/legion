package graph

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const asOfMemberReadsDescription = "This route keeps no history of its own and answers no as_of; it refuses as_of with 400 QUERY_KEY_UNKNOWN. " +
	"A read-only token that carries a cut reaches each single read named, which answers it as its own route answers that token: " +
	"at the cut where that route answers as_of, otherwise 403 " + contracts.DispatchAsOfTokenNotServed + " in that member's body."

// Read, in its own row file: the one field the read-only gate and the as_of gate read (refuseLimitedToken,
