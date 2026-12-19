package main

import (
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// publisherLanes are the three lanes of notifications.> that their publishers alone write, each
// with the publisher the publish route's refusal of the lane names. The Legion daemon trusts an
// event on Dispatch's lane as Dispatch's, and it applies a merge and a deciding review from an
// event on GitHub's lane; a reader of the CI lane (contracts.CITopicPrefix) takes each
// workflow_job, workflow_run and check_run there as GitHub's body, and each message on a
// repository's repair subject (contracts.GithubCIRepair) as Dispatch's read of GitHub. The publish
// deny of every other user's grant refuses a direct publish on each lane (packages/envoy/natsgrant,
// dispatchLane, githubLane and ciLane), and no grant reads an envelope's source. No grant can
// refuse a caller of this route on the two listeners whose own user holds a lane: the listener
// beside envoy-dispatch, which shares Dispatch's user, and the webhook listener. Each publisher
// writes its lane straight to NATS, so no caller of this route needs any of the lanes.
var publisherLanes = []struct{ prefix, publisher string }{
	{bus.DispatchTopicPrefix, "Dispatch"},
	{contracts.GithubTopicPrefix, "the listener that receives GitHub's webhook"},
	{contracts.CITopicPrefix, "the listener that receives GitHub's webhook or, on each repository's repair subject, Dispatch"},
}

// publisherSources are the sources one publisher alone writes under, each with that publisher.
// Envoy's clients show an envelope of source dispatch as Dispatch's delivery and one of source
// github as GitHub's event (packages/envoy-client's delivery.ts and dispatch-subscribe.ts), and a
// reader of the CI lane takes one of source dispatch-repair (contracts.CIRepairSource) as
// Dispatch's read of GitHub, so neither route takes any of them from a caller, but source dispatch
// from Dispatch, for its delivery of a post and for a role publish that asks for a keep time
// (refuseDispatchPost, parseKeepFor). Dispatch publishes source dispatch-repair straight to the
// bus alone. A Legion daemon's token may ask for a keep time too, under no source of a publisher's:
// a keep time makes no publish Dispatch's.
var publisherSources = []struct{ source, publisher string }{
	{"dispatch", "Dispatch"},
	{"github", "the listener that receives GitHub's webhook"},
	{contracts.CIRepairSource, "Dispatch, straight to the bus,"},
}

// publisherSourceRefusal is why a message under source, a source one publisher alone writes under
// (publisherSources), is refused, or "" for every other source. The source is trimmed as
// edgeSenderRefusal trims it, so " dispatch " is refused as dispatch is.
func publisherSourceRefusal(source string) string {
	source = strings.TrimSpace(source)
	for _, publisher := range publisherSources {
		if source == publisher.source {
			return "source " + source + " is refused: only " + publisher.publisher + " writes it, and a session reads a message under it as that publisher's own; name source agent, or none"
		}
	}
	return ""
}
