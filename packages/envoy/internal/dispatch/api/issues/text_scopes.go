package issues

import (
	"fmt"
	"hash"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func writeReaderScopes(hash hash.Hash, who model.Actor, scopes string) {
	core.WriteReader(hash, who)
	_, _ = fmt.Fprintf(hash, "scopes=%s\n", scopes)
}
