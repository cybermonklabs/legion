package issues

import (
	"fmt"
	"hash"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func writeReaderScopes(hash hash.Hash, who model.Actor, scopes string) {
	core.WriteReader(hash, who)
	_, _ = fmt.Fprintf(hash, "scopes=%s\n", scopes)
}
