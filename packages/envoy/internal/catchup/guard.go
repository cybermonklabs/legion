package catchup

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A write that expects its subject to hold no message, at 0 or at a delete marker's revision, can
// pass at nats-server v2.15.4 over a record the stream's leader cannot read
// (nats-io/nats-server#9072), so every such write of catch-up goes through the guard
// (bus.CreateIfAbsent), which reads the subject at the leader first.

// writeKind names an expect-empty write by the record it stores.
type writeKind string

const (
	kindCreation     writeKind = "creation"
	kindSlotFirst    writeKind = "slot-first"
	kindBudget       writeKind = "budget"
	kindProgress     writeKind = "progress"
	kindGeneration   writeKind = "generation"
	kindFallbackSync writeKind = "fallback-sync"
	kindStagedPart   writeKind = "staged-part"
	kindReadFence    writeKind = "read-fence"
	kindDeadLetter   writeKind = "dead-letter"
	kindNotice       writeKind = "notice"
	kindRateSlot     writeKind = "rate-slot"
	kindWitness      writeKind = "witness"
	kindServed       writeKind = "served"
	kindHoldFirst    writeKind = "hold-first"
	kindBudgetFirst  writeKind = "byte-budget-first"
)

// expectEmptyKinds is every expect-empty write of catch-up. A transfer's binding is none of its
// own: it rides on the slot record's first write or on a write of that record conditional on its
// revision.
var expectEmptyKinds = []writeKind{
	kindCreation, kindSlotFirst, kindBudget, kindProgress, kindGeneration, kindFallbackSync,
	kindStagedPart, kindReadFence, kindDeadLetter, kindNotice, kindRateSlot, kindWitness, kindServed,
	kindHoldFirst, kindBudgetFirst,
}

const (
	kindHeadCommit        writeKind = "head-commit"
	kindHeadConfirmation  writeKind = "head-confirmation"
	kindHeadWitnessRecord writeKind = "head-witness-record"
	kindHeadRetirement    writeKind = "head-retirement"
	kindHeadCollection    writeKind = "head-collection"
	kindHeadDelete        writeKind = "head-delete"
	kindFencedText        writeKind = "fenced-text"
	kindFencedIndexKey    writeKind = "fenced-index-key"
	kindFencedPart        writeKind = "fenced-part"
	kindReadFenceAbove    writeKind = "read-fence-above"
	kindValidationWrite   writeKind = "validation-write"
	kindSlotWrite         writeKind = "slot-write"
	kindSlotTake          writeKind = "slot-take"
	kindSlotRenewal       writeKind = "slot-renewal"
	kindCollectDelete     writeKind = "collect-delete"
	kindCollectStoreAgain writeKind = "collect-store-again"
	kindFallbackSyncAbove writeKind = "fallback-sync-above"
	kindBudgetWrite       writeKind = "budget-write"
	kindProgressWrite     writeKind = "progress-write"
	kindDeadLetterAgain   writeKind = "dead-letter-again"
	kindNoticeAgain       writeKind = "notice-again"
	kindSendWitness       writeKind = "send-witness"
)

var conditionalKinds = []writeKind{
	kindHeadCommit, kindHeadConfirmation, kindHeadWitnessRecord, kindHeadRetirement, kindHeadCollection,
	kindHeadDelete, kindFencedText, kindFencedIndexKey, kindFencedPart, kindReadFenceAbove,
	kindValidationWrite, kindSlotWrite, kindSlotTake, kindSlotRenewal, kindCollectDelete,
	kindCollectStoreAgain, kindFallbackSyncAbove, kindHoldRenewal, kindHoldDelete, kindBudgetWrite,
	kindBudgetCharge, kindBudgetRefund, kindProgressWrite, kindDeadLetterAgain, kindNoticeAgain,
	kindSendWitness,
}

func writeKindAt(revision uint64, empty, conditional writeKind) writeKind {
	if revision == 0 {
		return empty
	}
	return conditional
}

func fencedKind(key string) writeKind {
	if strings.Split(key, ".")[1] == native.ContextTopicKeyToken {
		return kindFencedText
	}
	return kindFencedPart
}

func (s *Service) fencedBatchRefused(ctx context.Context, batch []bus.BatchMessage, text string, headRevision uint64) error {
	for _, msg := range batch {
		kind := kindFencedIndexKey
		if msg.Subject == text {
			kind = kindFencedText
		}
		if err := s.hooks.conditional(ctx, kind, msg.Subject, headRevision); err != nil {
			return err
		}
	}
	return nil
}

// guardedStreams are the streams whose series of envoy_unreadable_subject_total the start declares
// at 0, so an alert on a series' increase sees its first unreadable record: those the guard reads,
// and ENVOY_MAILBOXES, where a claim's check (settleClaim) and a page (pageReadError) count too.
var guardedStreams = []string{contextRecordsStream, budgetStream, positionsStream, bus.Stream, native.MailboxStream, native.ControlStream}

// guardAPI is the JetStream API on conn that every guard read of catch-up goes through.
func (s *Service) guardAPI(conn *bus.Client) bus.JetStreamAPI {
	api := bus.JetStreamAPI{Requests: conn.APIRequester(), Unreadable: s.unreadable}
	if s.hooks.guardReads != nil {
		api = s.hooks.guardReads(api)
	}
	return api
}

// countUnreadable counts one unreadable subject of stream for a reader of catch-up that finds one
// outside the guard.
func (s *Service) countUnreadable(stream string) {
	s.unreadable.Inc([2]string{"stream", stream}, [2]string{"writer", bus.CatchupWriter})
}

// createIfAbsent makes write, an expect-empty write of kind to subject in stream on conn, through
// the guard (bus.CreateIfAbsent): write is handed the last sequence it expects, 0 or a delete
// marker's revision, and is not called over a value or over a record the leader cannot read.
// subject is the subject the expectation names.
func (s *Service) createIfAbsent(ctx context.Context, conn *bus.Client, stream, subject string, kind writeKind, write func(ctx context.Context, expected uint64) (uint64, error)) (uint64, error) {
	s.hooks.guardWrite(ctx, kind, subject)
	return bus.CreateIfAbsent(ctx, s.guardAPI(conn), stream, subject, bus.CatchupWriter, write)
}
