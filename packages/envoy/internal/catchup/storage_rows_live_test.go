//go:build natslive

package catchup_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// Catch-up reads ENVOY_NOTIFICATIONS by the two literal subjects its storage grant names, and by no
// other $JS.API. subject of that stream. One replica registers a context, follows a topic, checks
// its tail, reads a subject and takes Dispatch's removal; across its storage connection and its
// pinned one, the $JS.API. subjects that name ENVOY_NOTIFICATIONS, leaving out the
// catchup-retirements durable's own, are exactly $JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS and
// $JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS: a direct get, which any replica answers, is never sent.
func TestCatchupReadsNotificationsOnlyByTheTwoLiteralStreamSubjects(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	d.r.cover(d.a)
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.followed(betaTopic)
	if answer := c.tailCheck(); answer.Result == nil {
		t.Fatalf("the tail check was answered %s, want its result", encoded(answer))
	}
	reader := d.r.client(1, c.ctx)
	pageOf(t, "the stored read", reader.storedRead(readAfter(alphaTopic, d.r.writer.NotificationsIdentity(), 0, 10)))
	request := removal(rigSession, newChangeID(), alphaTopic)
	removedFrom(t, "Dispatch's removal", request, d.remove(request), 1, unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic}, []string{betaTopic}))
	if err := catchup.FlushForTest(testnats.Context(t), d.a.service); err != nil {
		t.Fatalf("flush the replica's connections: %v", err)
	}

	var named []string
	for _, subject := range slices.Concat(d.a.subjects(t), d.a.pinnedSubjects(t)) {
		if strings.HasPrefix(subject, "$JS.API.") && strings.Contains(subject, "."+bus.Stream) && !strings.Contains(subject, topology.CatchupRetirementsDurable) && !slices.Contains(named, subject) {
			named = append(named, subject)
		}
	}
	slices.Sort(named)
	if want := []string{"$JS.API.STREAM.INFO." + bus.Stream, "$JS.API.STREAM.MSG.GET." + bus.Stream}; !slices.Equal(named, want) {
		t.Errorf("the replica sent the $JS.API. subjects %v that name %s, want exactly %v", named, bus.Stream, want)
	}
}
