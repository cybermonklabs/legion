package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cievidence/kvask"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
)

const evidenceKind = "ci-source"

// evidenceValue is the current source series of one head. Sending state, retained
// revision text and transition accounting can be added without changing Record's
// public encoding or sharing this value with an older settlement-record reader.
// No source payload is kept in Store: each mutation reads the leader afresh.
type evidenceValue struct {
	Kind      string                `json:"kind"`
	Series    string                `json:"series"`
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
	return "$KV." + cievidence.EvidenceBucketName + "." + evidencePrefix(head) + ">"
}

// readEvidence uses STREAM.MSG.GET, not a direct get: a direct get may be
// answered by a replica behind the leader. jetstream.Stream.GetLastMsgForSubject
// chooses a direct get on an AllowDirect bucket and offers no leader-only option.
// Keep the response's JetStream API error, including its numeric error code.
func (s *Store) readEvidence(ctx context.Context, head cievidence.Head) (evidenceValue, uint64, error) {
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
	}{evidenceFilter(head)})
	if err != nil {
		return evidenceValue{}, 0, err
	}
	msg, err := js.Conn().RequestWithContext(ctx, strings.TrimSuffix(prefix, ".")+".STREAM.MSG.GET.KV_"+cievidence.EvidenceBucketName, request)
	if err != nil {
		return evidenceValue{}, 0, err
	}
	var response struct {
		Error   *jetstream.APIError `json:"error"`
		Message *struct {
			Subject  string `json:"subject"`
			Sequence uint64 `json:"seq"`
			Data     []byte `json:"data"`
		} `json:"message"`
	}
	if err := json.Unmarshal(msg.Data, &response); err != nil {
		return evidenceValue{}, 0, fmt.Errorf("cistore: decode head leader response: %w", err)
	}
	if response.Error != nil {
		if response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound {
			return evidenceValue{}, 0, nil
		}
		return evidenceValue{}, 0, response.Error
	}
	if response.Message == nil || response.Message.Sequence == 0 {
		return evidenceValue{}, 0, jetstream.ErrInvalidJetStreamResponse
	}
	var value evidenceValue
	if err := json.Unmarshal(response.Message.Data, &value); err != nil {
		return value, 0, fmt.Errorf("cistore: decode evidence of %s: %w", head, err)
	}
	want := "$KV." + cievidence.EvidenceBucketName + "." + evidencePrefix(head) + "src." + value.Series
	if value.Kind != evidenceKind || value.Series == "" || value.Record.Head != head || response.Message.Subject != want {
		return evidenceValue{}, 0, fmt.Errorf("cistore: invalid source evidence of %s at %s", head, response.Message.Subject)
	}
	return value, response.Message.Sequence, nil
}

func evidenceConflict(err error) bool {
	var api *jetstream.APIError
	return errors.As(err, &api) && (api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant)
}

// changeEvidence is the one evidence write path. The filter expectation fences
// the whole head, including competing creations, rather than one source key or
// the entire stream. A refused expectation rereads and reapplies the mutation.
func (s *Store) changeEvidence(ctx context.Context, head cievidence.Head, apply func(*evidenceValue, uint64) bool) (evidenceValue, bool, error) {
	if !s.evidence.Opened() {
		return evidenceValue{}, false, nil
	}
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return evidenceValue{}, false, err
		}
		value, frontier, err := s.readEvidence(ctx, head)
		if err != nil {
			return evidenceValue{}, false, err
		}
		next := value.Seq + 1
		if now := s.clock.Now().UnixMicro(); now > 0 && uint64(now) > next {
			next = uint64(now)
		}
		if value.Seq == 0 {
			value = evidenceValue{Kind: evidenceKind, Series: id.New(), Record: cievidence.Record{Head: head}}
		}
		changed := apply(&value, next)
		if changed {
			value.Seq = next
			if value.LowestSeq == 0 {
				value.LowestSeq = next
			}
			value.Complete = value.Read != nil && !value.holdsForRead()
			buf, err := s.encodeEvidence(&value)
			if err != nil {
				return evidenceValue{}, false, err
			}
			subject := "$KV." + cievidence.EvidenceBucketName + "." + evidencePrefix(head) + "src." + value.Series
			_, err = s.evidence.Streams().PublishMsg(ctx, &nats.Msg{Subject: subject, Data: buf}, jetstream.WithExpectLastSequenceForSubject(frontier, evidenceFilter(head)), jetstream.WithExpectStream("KV_"+cievidence.EvidenceBucketName))
			if evidenceConflict(err) {
				if err := s.clock.Sleep(ctx, casBackoff(attempt)); err != nil {
					return evidenceValue{}, false, err
				}
				continue
			}
			if err != nil {
				return evidenceValue{}, false, fmt.Errorf("cistore: write evidence of %s: %w", head, err)
			}
		}
		if value.AskReason != "" {
			_, err = kvask.Ask(ctx, s.kv().WatchHandle(), cievidence.ReadRequest{Head: head, Reason: value.AskReason, AskedAt: s.clock.Now()})
			if err != nil {
				return value, changed, err
			}
		}
		return value, changed, nil
	}
}

func (s *Store) encodeEvidence(value *evidenceValue) ([]byte, error) {
	buf, err := json.Marshal(value)
	if err != nil || len(buf) <= maxRecordBytes {
		return buf, err
	}
	// Drop output before any identity or source state. The change still contains
	// every run and status. No frozen publication text is trimmed here.
	for i := range value.Record.CheckRuns {
		value.Record.CheckRuns[i].Output = cievidence.Output{}
	}
	buf, err = json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(buf) > maxRecordBytes {
		err = fmt.Errorf("%w: evidence of %s is %d bytes without output, bound %d", bus.ErrTooLarge, value.Record.Head, len(buf), maxRecordBytes)
		s.logger.Slog().Warn("ci evidence record refused", "repo", value.Record.Head.Owner+"/"+value.Record.Head.Repo, "sha", value.Record.Head.SHA, "reason", err)
		return nil, err
	}
	s.logger.Slog().Warn("ci evidence output dropped at record bound", "repo", value.Record.Head.Owner+"/"+value.Record.Head.Repo, "sha", value.Record.Head.SHA, "bytes", len(buf), "bound", maxRecordBytes)
	return buf, nil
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
