//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7179
//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7179
package main

import (
	"context"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func ciRecordReaders(client *bus.Client, settlerOpts ...cistore.ReaderOption) (window, settler *cistore.ClientReader) {
	return cistore.NewClientReader(client), cistore.NewClientReader(client, append([]cistore.ReaderOption{cistore.WithSettlerLookup()}, settlerOpts...)...)
}

func startCIRecordRevisions(ctx context.Context, client *bus.Client) *cistore.RecordRevisions {
	revisions := cistore.NewRecordRevisions(client, clock.Real())
	go revisions.Run(ctx)
	return revisions
}

type ciRecordStamps struct{ records *cistore.ClientReader }

func (s ciRecordStamps) Stamp(ctx context.Context, owner, repo, number, sha string) (core.CIStamp, bool, error) {
	state, found, err := s.records.Head(ctx, owner, repo, number, sha)
	if err != nil || !found {
		return core.CIStamp{}, false, err
	}
	return core.CIStamp{VerifiedRev: state.VerifiedRev, VerifiedStream: state.VerifiedStream}, true, nil
}
