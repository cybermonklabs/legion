//go:build natslive

package catchup_test

import (
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *rig) records(sid, cid string) []storedRecord {
	r.t.Helper()
	var records []storedRecord
	seen := map[string]bool{}
	for _, record := range r.writer.Records(sid, cid) {
		if record.Value == nil || seen[record.Value.Change.ID] {
			continue
		}
		seen[record.Value.Change.ID] = true
		records = append(records, storedRecord{
			seq: record.Seq, revision: record.Revision, record: *record.Value, header: nats.Header(record.Header),
		})
	}
	return records
}

func (r *rig) headTopics(sid, cid string, digests []string) []string {
	r.t.Helper()
	topics := make([]string, 0, len(digests))
	for _, digest := range digests {
		subject, err := native.ContextTopicKeySubject(sid, cid, digest)
		if err != nil {
			r.t.Fatal(err)
		}
		msg, err := catchup.LastBySubject(testnats.Context(r.t), r.js, catchuptest.ContextRecordsStream, subject)
		if err != nil {
			r.t.Fatalf("read topic text %s: %v", subject, err)
		}
		topic, err := listenerwire.DecodeCatchupTopicText(msg.Data)
		if err != nil {
			r.t.Fatal(err)
		}
		if actual, err := native.TopicDigest(topic); err != nil || actual != digest {
			r.t.Fatalf("topic %q hashes to %s (%v), not its key %s", topic, actual, err, digest)
		}
		topics = append(topics, topic)
	}
	slices.Sort(topics)
	return topics
}

func (c *contextClient) testChange(kind listenerwire.CatchupContextRecordKind, topics ...string) uint64 {
	c.t.Helper()
	return c.r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID: c.sid, ContextID: c.ctx, Kind: kind, Change: newChangeID(), Topics: topics,
	})
}

// testOwnerRetirement is the partition owner's retirement of c that names the record at named, sent
// through catchup-retirements (catchuptest.Writer.ContextRecord): the position of the retirement a
// replica committed for it, or 0 where it committed none.
func (c *contextClient) testOwnerRetirement(named uint64) uint64 {
	c.t.Helper()
	term := uint64(1)
	return c.r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID: c.sid, ContextID: c.ctx, Kind: listenerwire.CatchupContextOwnerRetirement,
		NamedSeq: &named, Term: &term,
	})
}
