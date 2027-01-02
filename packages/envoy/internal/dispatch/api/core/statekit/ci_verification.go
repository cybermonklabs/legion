package statekit

import (
	"context"
)

type CIStamp struct {
	VerifiedRev    uint64
	VerifiedStream int64
}

type CIStamps interface {
	Stamp(ctx context.Context, owner, repo, number, sha string) (CIStamp, bool, error)
}
