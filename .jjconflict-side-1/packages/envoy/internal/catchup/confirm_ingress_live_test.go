//go:build natslive

package catchup_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// recordConfirmationIngress records, at each server's parser, every publish on the subjects a
// catch-up answer or frame can take. It must run before the replicas dial, since a server fixes a
// connection's tracing when it accepts the connection.
func recordConfirmationIngress(t *testing.T, r *rig) []*testnats.ClientIngress {
	t.Helper()
	var ingress []*testnats.ClientIngress
	for _, server := range r.cluster.Servers {
		ingress = append(ingress, server.RecordClientPublishes(t, native.SessionLivePrefix, "_R_.", "_INBOX_envoy."))
	}
	return ingress
}

// requireNoContentIngress fails t if any server parsed, at or after after, a frame of one of N's
// copies of P or a stored-read answer that carries a message of the case's closed subject.
func requireNoContentIngress(t *testing.T, c *closingSendCase, ingress []*testnats.ClientIngress, after time.Time) {
	t.Helper()
	for _, recorder := range ingress {
		for _, publish := range recorder.Publishes(t) {
			if publish.At.Before(after) {
				continue
			}
			if frame, err := native.DecodeFrame(publish.Header, publish.Data); err == nil && frame.Item.Type == native.ItemTypeCopy && slices.Contains(c.copies, frame.Sequence) {
				t.Errorf("server %s parsed a frame of N's copy %d of P from client %d on %s after the confirmation", publish.Server, frame.Sequence, publish.Client, publish.Subject)
			}
			answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](publish.Data)
			if err != nil || answer.Result == nil {
				continue
			}
			for _, message := range answer.Result.Messages {
				if message.Subject == c.subject {
					t.Errorf("server %s parsed a stored-read answer carrying %s at %d from client %d after the confirmation", publish.Server, message.Subject, message.Seq, publish.Client)
				}
			}
		}
	}
}

func requireCheckedPublicContent(t *testing.T, c *closingSendCase, msg bus.SubjectWrite) {
	t.Helper()
	if frame, err := native.DecodeFrame(msg.Header, msg.Data); err == nil && frame.Item.Type == native.ItemTypeCopy && slices.Contains(c.copies, frame.Sequence) {
		return
	}
	if answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](msg.Data); err == nil && answer.Result != nil {
		for _, item := range answer.Result.Messages {
			if item.Subject == c.subject {
				return
			}
		}
	}
	t.Fatal("the handover hold contains no checked copy of P for N; it cannot test the stale-public send")
}

func confirmedBy(t *testing.T, identity string, seq uint64, logs ...*confirmationLog) (confirmationStoreEvent, confirmationReadEvent) {
	t.Helper()
	type found struct {
		log    *confirmationLog
		stored confirmationStoreEvent
	}
	got := testwait.Until(t, fmt.Sprintf("an acknowledged record of copy %d of %s or a later copy", seq, identity), func() (found, bool) {
		for _, log := range logs {
			for _, event := range log.stores.all() {
				if event.err == nil && event.record.StreamID == identity && event.record.Confirmed >= seq {
					return found{log, event}, true
				}
			}
		}
		return found{}, false
	})
	return got.stored, got.log.read(t, identity, got.stored.record.Confirmed)
}

// requireLocalSendingCloses waits until the replica itself has closed each admitted sending
// connection of dials, and fails t where a close came at or after the exp its callout admission set.
func requireLocalSendingCloses(t *testing.T, closed *recorder[leaseSocket], dials []testnats.CatchupCalloutRequest) {
	t.Helper()
	testwait.Until(t, "the replica's own close of each admitted sending connection", func() ([]string, bool) {
		var missing []string
		for _, dial := range dials {
			if !dial.Admitted || !strings.HasPrefix(dial.Name, catchup.ServiceName+"-send") {
				continue
			}
			i := slices.IndexFunc(closed.all(), func(socket leaseSocket) bool { return socket.connection == dial.Connection })
			if i < 0 {
				missing = append(missing, dial.Connection)
				continue
			}
			if at := closed.all()[i].at; !at.Before(dial.Expires) {
				t.Fatalf("the replica closed sending connection %s at %s, not before exp %s", dial.Connection, at, dial.Expires)
			}
		}
		return missing, len(missing) == 0
	})
}
