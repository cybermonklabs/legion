package main

import (
	"context"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func ciRecordReaders(client *envoybus.Publisher, scanClock clock.Clock) (window, settler *delivery.HubCIRecords) {
	return delivery.NewHubCIRecords(client, false, nil), delivery.NewHubCIRecords(client, true, scanClock)
}

func startCIRecordRevisions(ctx context.Context, client *envoybus.Publisher) *envoybus.CIRecordRevisions {
	revisions := client.CIRecordRevisions(clock.Real())
	go revisions.Run(ctx)
	return revisions
}

type ciRecordStamps struct{ records delivery.CIRecords }

func (s ciRecordStamps) Stamp(ctx context.Context, owner, repo, number, sha string) (api.CIStamp, bool, error) {
	state, found, err := s.records.Head(ctx, owner, repo, number, sha)
	if err != nil || !found {
		return api.CIStamp{}, false, err
	}
	return api.CIStamp{VerifiedRev: state.VerifiedRev, VerifiedStream: state.VerifiedStream}, true, nil
}
