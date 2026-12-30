package intake

import (
	"testing"

	"github.com/sjawhar/envoy/consumernames"
)

func TestAnIssuesNextEventSettlesTheGivenUpOneBeforeItAcrossAChangeOfVisibility(t *testing.T) {
	t.Parallel()
	pair := readBackPair(t, "issue-updated")
	public := "notifications.dispatch.issue.ACME." + pair.key + ".issue.updated"
	private := "private.ACME." + public
	privateLane := consumernames.DaemonConsumerName("ACME", consumernames.DaemonPrivateDispatch)
	onSubject := func(envelope []byte, subject string) []byte {
		return editedJSON(t, envelope, func(fields map[string]any) { fields["topic"] = subject })
	}
	for _, tc := range []struct {
		name                        string
		givenConsumer, givenSubject string
		laterConsumer, laterSubject string
	}{
		{name: "made private, the default daemon", givenConsumer: readBackConsumer, givenSubject: public, laterConsumer: readBackConsumer, laterSubject: private},
		{name: "made private, a scoped daemon", givenConsumer: readBackConsumer, givenSubject: public, laterConsumer: privateLane, laterSubject: private},
		{name: "made public, the default daemon", givenConsumer: readBackConsumer, givenSubject: private, laterConsumer: readBackConsumer, laterSubject: public},
		{name: "made public, a scoped daemon", givenConsumer: privateLane, givenSubject: private, laterConsumer: readBackConsumer, laterSubject: public},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newReadBack(t)
			r.feed.store(pair.key, pair.id, pair.event)
			earlier := r.feed.renumbered(t, editedEnvelope(t, pair.envelope, func(event map[string]any) { event["seq"] = pair.seq - 1 }), pair.id-1)
			given := r.givenUpOn(tc.givenConsumer, tc.givenSubject, onSubject(earlier, tc.givenSubject), 10)

			later := r.deliver(newDelivery(t, tc.laterConsumer, tc.laterSubject, onSubject(pair.envelope, tc.laterSubject), 12, readBackStored))
			if acks, terms, naks := later.asked(); acks != 1 || terms != 0 || len(naks) != 0 {
				t.Fatalf("the later event was acknowledged %d times, terminated %d times and returned %v, want one acknowledgement; log:\n%s", acks, terms, naks, r.logs.String())
			}
			_, applied := r.facts.handed()
			var seqs []int64
			for _, fact := range applied {
				issue, ok := fact.(DispatchIssue)
				if !ok || issue.Key != pair.key {
					t.Fatalf("the handler applied %+v, want events of %s alone", fact, pair.key)
				}
				seqs = append(seqs, issue.Seq)
			}
			if len(seqs) != 2 || seqs[0] != pair.seq-1 || seqs[1] != pair.seq {
				t.Fatalf("the events of %s applied in the order %v, want %d before %d, each once", pair.key, seqs, pair.seq-1, pair.seq)
			}
			if settled, found := intakeRecordOf(t, r.raw, tc.givenConsumer, 10); !found || settled.ID != given.ID || settled.ClosedAt.IsZero() {
				t.Fatalf("the give-up of the earlier event stands as %+v (found %t), want it closed", settled, found)
			}
		})
	}
}
