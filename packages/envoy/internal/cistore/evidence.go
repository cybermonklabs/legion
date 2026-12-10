package cistore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
)

const evidenceKind = "ci-source"

// evidenceValue is one source series of a head, at its key src.<series> (D3): the head's current
// evidence, the current revision it owes (Seq, LowestSeq, Complete and AnswersRead, with the
// record), at most one kept revision's frozen text (Kept) and the head's transition ledger as of
// the transition that wrote it. The current revision's text is the encoding of this value's
// revision (evidenceValue.revision), fixed once its first send begins, since from then on a change
// keeps it in the kept slot before it replaces it (sourceTransition). The value is never shared
// with an older settlement-record reader. No source payload is kept in Store: each mutation reads
// the leader afresh.
type evidenceValue struct {
	Kind   string `json:"kind"`
	Series string `json:"series"`
	// Seq is the sequence of the head's newest change, the current revision's, and LowestSeq the
	// first change the current revision carries: a change that joins the revision advances Seq
	// alone (D3).
	Seq       uint64                `json:"seq"`
	LowestSeq uint64                `json:"lowest_seq"`
	Complete  bool                  `json:"complete"`
	Record    cievidence.Record     `json:"record"`
	Read      *cievidence.ReadPoint `json:"read,omitempty"`
	// Equal reads leave the model's source projection unchanged. Their completed
	// read horizons still order a delayed, differing read answer by CompareRun.
	EqualReads       map[int64]cievidence.ReadPoint `json:"equal_reads,omitempty"`
	Suites           map[string]evidenceSuite       `json:"suites,omitempty"`
	TerminalStatuses []cievidence.Status            `json:"terminal_statuses,omitempty"`
	// HeldStatuses names each context whose newest status the bridge took from a pull request's
	// record the build before wrote, which keeps no GitHub id or creator of it (bridgeStatus): a
	// read answer's status of the context, or an observation's, ends the hold. Until then no
	// revision carries it and the record is not complete, as for a held run.
	HeldStatuses []string `json:"held_statuses,omitempty"`
	// A failed Ask is retried even when the redelivered observation is Equal.
	AskReason string `json:"ask_reason,omitempty"`
	// AnswersRead says a change the current revision carries was a read answer's (RecordAnswer).
	AnswersRead bool `json:"answers_read,omitempty"`
	// Kept is the one revision the head owes besides the current one: its range and its text,
	// frozen when a change replaced it as the current revision (D3, healthy changes). It is kept
	// until a change finds it acknowledged.
	Kept *keptRevision `json:"kept,omitempty"`
	// Ledger is the head's ledger as of the transition that wrote this value (headLedger).
	Ledger headLedger `json:"ledger"`
}

// keptRevision is a revision a source series keeps besides its current one: its inclusive range
// and its text, which no later change rewrites.
type keptRevision struct {
	Seq       uint64          `json:"seq"`
	LowestSeq uint64          `json:"lowest_seq"`
	Text      json.RawMessage `json:"text"`
}

type evidenceSuite struct {
	Suite
	WorkflowEvent string `json:"workflow_event,omitempty"`
}

// WithEvidenceBucket supplies an already-open evidence bucket. With it, every
// write goes into the head's evidence record and the record of the pull request
// it names is derived from that (writeHead). With none, the store folds each
// pull request's record by the build before's rules alone. Open never provisions
// evidence storage; the caller owns its readiness and lifetime.
func WithEvidenceBucket(kv bus.KeyValue) Option {
	return func(o *openOpts) { o.evidence = kv }
}

// WithWriterEvidenceBucket supplies the same evidence bucket to Dispatch's writer.
func WithWriterEvidenceBucket(kv bus.KeyValue) WriterOption {
	return func(o *writerOpts) { o.evidence = kv }
}

func evidencePrefix(head cievidence.Head) string {
	return "head." + cievidence.Segment(head.Owner) + "." + cievidence.Segment(head.Repo) + "." + cievidence.Segment(head.SHA) + "."
}

func evidenceFilter(head cievidence.Head) string {
	return evidenceSubject(head, ">")
}

// evidenceSubject is the subject of key, one key of head's state (sourceKeyPrefix, sentKey), in the
// evidence bucket's stream.
func evidenceSubject(head cievidence.Head, key string) string {
	return "$KV." + cievidence.EvidenceBucketName + "." + evidencePrefix(head) + key
}

// evidenceStream is the stream that holds the evidence bucket.
const evidenceStream = "KV_" + cievidence.EvidenceBucketName

// leaderMessage is a message of the evidence bucket's stream as its leader's STREAM.MSG.GET answers
// it: its subject, its stream sequence, its data and when the leader stored it.
type leaderMessage struct {
	Subject  string    `json:"subject"`
	Sequence uint64    `json:"seq"`
	Data     []byte    `json:"data"`
	Time     time.Time `json:"time"`
}

// lastOnLeader is the last message of the evidence bucket's stream on filter, a subject or a subject
// pattern, as the stream's leader holds it, and false where it holds none. It uses STREAM.MSG.GET,
// not a direct get: a direct get may be answered by a replica behind the leader.
// jetstream.Stream.GetLastMsgForSubject chooses a direct get on an AllowDirect bucket and offers no
// leader-only option. It keeps the response's JetStream API error, with its numeric error code.
func (s *Store) lastOnLeader(ctx context.Context, filter string) (leaderMessage, bool, error) {
	js := s.evidence.Streams()
	opts := js.Options()
	prefix := opts.APIPrefix
	if opts.Domain != "" {
		prefix = "$JS." + opts.Domain + ".API"
	}
	if prefix == "" {
		prefix = "$JS.API"
	}
	request, err := json.Marshal(struct {
		LastFor string `json:"last_by_subj"`
	}{filter})
	if err != nil {
		return leaderMessage{}, false, err
	}
	msg, err := js.Conn().RequestWithContext(ctx, strings.TrimSuffix(prefix, ".")+".STREAM.MSG.GET."+evidenceStream, request)
	if err != nil {
		return leaderMessage{}, false, err
	}
	var response struct {
		Error   *jetstream.APIError `json:"error"`
		Message *leaderMessage      `json:"message"`
	}
	if err := json.Unmarshal(msg.Data, &response); err != nil {
		return leaderMessage{}, false, fmt.Errorf("cistore: decode head leader response: %w", err)
	}
	if response.Error != nil {
		if response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound {
			return leaderMessage{}, false, nil
		}
		return leaderMessage{}, false, response.Error
	}
	if response.Message == nil || response.Message.Sequence == 0 {
		return leaderMessage{}, false, jetstream.ErrInvalidJetStreamResponse
	}
	return *response.Message, true, nil
}

// readEvidence is head's current source series as the stream's leader holds it, with the stream
// sequence of its message, or the zero value and 0 where the head has none.
func (s *Store) readEvidence(ctx context.Context, head cievidence.Head) (evidenceValue, uint64, error) {
	msg, ok, err := s.lastOnLeader(ctx, evidenceSubject(head, sourceKeyPrefix+">"))
	if err != nil || !ok {
		return evidenceValue{}, 0, err
	}
	value, err := decodeSource(head, msg)
	if err != nil {
		return evidenceValue{}, 0, err
	}
	return value, msg.Sequence, nil
}

// decodeSource is msg, a message of head's source keys, as its source series.
func decodeSource(head cievidence.Head, msg leaderMessage) (evidenceValue, error) {
	var value evidenceValue
	if err := json.Unmarshal(msg.Data, &value); err != nil {
		return evidenceValue{}, fmt.Errorf("cistore: decode evidence of %s: %w", head, err)
	}
	if value.Kind != evidenceKind || value.Series == "" || value.Record.Head != head || msg.Subject != evidenceSubject(head, sourceKeyPrefix+value.Series) {
		return evidenceValue{}, fmt.Errorf("cistore: invalid source evidence of %s at %s", head, msg.Subject)
	}
	return value, nil
}

// RecordAnswer folds a whole GitHub read, including its source boundary and read
// time. It commits even if every run is Equal: the version answers that read.
// It names no pull request, so it writes no pull request's record (writeHead):
// the next write that names one derives that record from the evidence record.
func (w *Writer) RecordAnswer(ctx context.Context, answer cievidence.ReadAnswer) (uint64, error) {
	return w.store.RecordAnswer(ctx, answer)
}

func (s *Store) RecordAnswer(ctx context.Context, answer cievidence.ReadAnswer) (uint64, error) {
	if answer.Read.ReadAt.IsZero() {
		return 0, fmt.Errorf("cistore: a read answer of %s has no read time", answer.Head)
	}
	value, _, err := s.writeHead(ctx, answer.Head, nil, func(value *evidenceValue, seq uint64) bool {
		point := answer.Read
		for _, run := range answer.CheckRuns {
			run.Read = &point
			value.takeRun(run, seq)
		}
		for _, status := range answer.Statuses {
			value.takeStatus(status)
		}
		if value.Read == nil || !answer.Read.ReadAt.Before(value.Read.ReadAt) {
			point := answer.Read
			value.Read = &point
		}
		value.AskReason = ""
		value.AnswersRead = true
		value.askForHeldRuns()
		return true
	})
	return value.Seq, err
}

// parseEvidenceTime keeps GitHub's absent or null time as zero, not arrival time.
func parseEvidenceTime(value string) time.Time {
	at, _ := time.Parse(time.RFC3339Nano, value)
	return at
}
