package cistore

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The webhook regression uses the same revision fixtures and assertions as the package's internal
// tests without importing the webhook package into cistore's test build.
var (
	NewRevisionRigForTest         = newRevisionRig
	EvidenceBucketConfigForTest   = evidenceBucketConfig
	WatchHeadWritesForTest        = watchHeadWrites
	CapturedRunAtForTest          = capturedRunAt
	CapturedEvidenceRunForTest    = capturedEvidenceRun
	ObserveEvidenceForTest        = observeEvidence
	LedgerOfForTest               = ledgerOf
	LoggedLinesForTest            = loggedLines
	AssertNoHeadOwesAThirdForTest = assertNoHeadOwesAThird
	RevisionStateTableForTest     = testTheRevisionStateTable
)

type RevisionHeadSnapshotForTest = headSnapshot
type RevisionPublishHandleForTest = revisionsHandle

const (
	RevisionTransitionAckForTest    = transitionAck
	RevisionTransitionChangeForTest = transitionChange
	RevisionRefusedSlotsFullForTest = refusedSlotsFull
)

func (r *revisionRig) ConnectionForTest() *nats.Conn         { return r.conn }
func (r *revisionRig) JetStreamForTest() jetstream.JetStream { return r.js }
func (r *revisionRig) EvidenceForTest() jetstream.KeyValue   { return r.evidence }
func (r *revisionRig) StoreForTest() *Store                  { return r.store }
func (r *revisionRig) LogsForTest() *logtest.Buffer          { return r.logs }

func (r *revisionRig) MakeStreamForTest(t *testing.T, edit func(*jetstream.StreamConfig)) jetstream.Stream {
	return r.makeStream(t, edit)
}

func (r *revisionRig) DurableForTest(t *testing.T) jetstream.Consumer { return r.durable(t) }

func (r *revisionRig) StartLoopForTest(t *testing.T, store *Store, config RevisionLoopConfig) (*RevisionLoop, func()) {
	return r.startLoop(t, store, config)
}

func (r *revisionRig) ReceiveForTest(t *testing.T, consumer jetstream.Consumer, n int) []receivedRevision {
	return r.receive(t, consumer, n)
}

func (r *revisionRig) SnapshotForTest(t *testing.T, head cievidence.Head) *headSnapshot {
	return r.snapshot(t, head)
}

func (r *revisionRig) AwaitSnapshotForTest(t *testing.T, head cievidence.Head, what string, holds func(RevisionHeadSnapshotForTest) bool) headSnapshot {
	return r.awaitSnapshot(t, head, what, holds)
}

func (r *revisionRig) SetSlotHookForTest(hook func(cievidence.Head)) { r.store.slotHook = hook }

func (r *revisionRig) RefusalsForTest(repo, reason string) uint64 {
	return r.store.refusals.count(repo, reason)
}

func (s headSnapshot) SourceSeqForTest() uint64                 { return s.source.Seq }
func (s headSnapshot) FrontierForTest() uint64                  { return s.frontier }
func (s headSnapshot) ActivatedForTest() bool                   { return s.activated() }
func (s headSnapshot) OwedForTest() []owedRevision              { return s.owed() }
func (r receivedRevision) RevisionForTest() cievidence.Revision { return r.revision }
func (w *headWrites) AllForTest() []*nats.Msg                   { return w.all() }

func (h *revisionsHandle) HoldPublishesForTest(entered chan<- int) func() {
	return h.holdPublishes(entered)
}
