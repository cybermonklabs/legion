package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
)

type withdrawalSelection struct {
	Role          string `json:"role"`
	FrameSequence uint64 `json:"frame_sequence"`
}

type withdrawalWriteSet struct {
	Frames []withdrawalSelection `json:"frames"`
	Count  int                   `json:"count"`
}

// withdrawalState is an audit entry's evidence state, written as is in the audit's JSON.
type withdrawalState string

const (
	// withdrawalUnknown: a read did not answer, a record does not decode, a kept record's subject
	// names no role's copy lane, or a legacy mark contradicts its own original.
	withdrawalUnknown withdrawalState = "unknown"
	// withdrawalMissing: a validated legacy mark whose fact the index does not hold yet.
	withdrawalMissing withdrawalState = "missing"
	// withdrawalIndexed: the index holds the validated fact.
	withdrawalIndexed withdrawalState = "indexed"
	// withdrawalObsolete: the original is authoritatively absent from the notification stream.
	withdrawalObsolete withdrawalState = "obsolete"
	// withdrawalConflict: an index fact does not decode or contradicts its original, or a legacy
	// mark's retained fact contradicts it.
	withdrawalConflict withdrawalState = "conflict"
	// withdrawalOutOfScope: the original is a kept forward or a legacy late frame.
	withdrawalOutOfScope withdrawalState = "out_of_scope"
)

// obsoleteOriginal is the reason of every obsolete entry.
const obsoleteOriginal = "validated past original sequence is authoritatively absent from the notification stream"

type withdrawalEvidence struct {
	withdrawalSelection
	State          withdrawalState `json:"state"`
	LegacySequence uint64          `json:"legacy_sequence,omitempty"`
	IndexSequence  uint64          `json:"index_sequence,omitempty"`
	Reason         string          `json:"reason,omitempty"`
	fact           withdrawalFact
	// legacySubject is the lane on which the audit found the legacy mark.
	legacySubject string
	// forwarded is the original's envelope, which the bootstrap validates its write against.
	forwarded contracts.Envelope
}

type withdrawalAudit struct {
	Complete bool                  `json:"complete"`
	Stream   string                `json:"stream"`
	StreamID string                `json:"stream_id"`
	Cut      uint64                `json:"cut"`
	Config   nats.StreamConfig     `json:"stream_config"`
	Evidence []withdrawalEvidence  `json:"evidence"`
	Missing  withdrawalWriteSet    `json:"missing"`
	Written  []withdrawalSelection `json:"written"`
}

// withdrawalIndexCommand is dispatched before normal configuration, HTTP binding, owning-stream
// setup, leases, bucket opens, consumers or registrations. Its bus owns no stream or bucket.
func withdrawalIndexCommand(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || (args[0] != "audit" && args[0] != "bootstrap") {
		return errors.New("usage: envoy-listener withdrawal-index audit | bootstrap --write-set <path>")
	}
	flags := flag.NewFlagSet("withdrawal-index "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	var path string
	if args[0] == "bootstrap" {
		flags.StringVar(&path, "write-set", "", "JSON file of the approved roles, original frame sequences and count")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("withdrawal-index accepts no positional arguments after its mode")
	}
	var set withdrawalWriteSet
	if args[0] == "bootstrap" {
		if path == "" {
			return errors.New("bootstrap requires --write-set; missing input authorizes no writes")
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		decoder := json.NewDecoder(file)
		decoder.DisallowUnknownFields()
		err = decoder.Decode(&set)
		if err == nil {
			var extra any
			if end := decoder.Decode(&extra); !errors.Is(end, io.EOF) {
				err = errors.New("write set must contain one JSON object")
			}
		}
		closeErr := file.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if err := validateWithdrawalWriteSet(set); err != nil {
			return err
		}
	}
	cfg, err := config.Load(9020)
	if err != nil {
		return err
	}
	instance, err := listenerInstance()
	if err != nil {
		return err
	}
	client, err := bus.Connect(cfg.NATSURLs, bus.WithName("envoy-withdrawal-index "+args[0]+" "+instance))
	if err != nil {
		return err
	}
	defer client.Close()
	var audit withdrawalAudit
	if args[0] == "audit" {
		audit, err = auditWithdrawalIndex(context.Background(), client)
	} else {
		audit, err = bootstrapWithdrawalIndex(context.Background(), client, set, client.PublishRetainedIfAbsent)
	}
	if writeErr := json.NewEncoder(stdout).Encode(audit); writeErr != nil {
		return errors.Join(err, writeErr)
	}
	return err
}

func validateWithdrawalWriteSet(set withdrawalWriteSet) error {
	if set.Frames == nil || set.Count != len(set.Frames) {
		return errors.New("write set must name frames and their exact count")
	}
	seen := make(map[withdrawalSelection]bool, len(set.Frames))
	for _, frame := range set.Frames {
		if _, err := withdrawalIndexSubject(frame.Role, frame.FrameSequence); err != nil {
			return err
		}
		if seen[frame] {
			return fmt.Errorf("write set repeats role %s's frame %d", frame.Role, frame.FrameSequence)
		}
		seen[frame] = true
	}
	return nil
}

func auditWithdrawalIndex(ctx context.Context, client *bus.Client) (withdrawalAudit, error) {
	audit := withdrawalAudit{Stream: bus.Stream, Evidence: []withdrawalEvidence{}, Missing: withdrawalWriteSet{Frames: []withdrawalSelection{}}, Written: []withdrawalSelection{}}
	info, err := client.JS().StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return audit, err
	}
	audit.StreamID, audit.Cut = info.Created.UTC().Format(time.RFC3339Nano), info.State.LastSeq
	audit.Config = info.Config
	seen := map[withdrawalSelection]bool{}
	var failures []error
	for _, filter := range [...]string{bus.KeptRoleSubject(">"), bus.KeptRoleForSubjects(">")} {
		for next := uint64(1); next <= audit.Cut; {
			mark, err := nextStoredThrough(ctx, client, filter, next, audit.Cut)
			if errors.Is(err, nats.ErrMsgNotFound) {
				break
			}
			if err != nil {
				failures = append(failures, err)
				break
			}
			next = mark.Sequence + 1
			lane, ok := keptLaneOf(mark.Subject)
			if !ok {
				// Neither filter selects a cursor, an expiry notice or an index record, so a record
				// whose subject names no role's copy lane is one this audit cannot read: whether it is
				// a legacy mark is unknown, and the audit is incomplete.
				err = fmt.Errorf("kept record %d on %s: its subject names no role's copy lane", mark.Sequence, mark.Subject)
				audit.Evidence = append(audit.Evidence, withdrawalEvidence{State: withdrawalUnknown, LegacySequence: mark.Sequence, Reason: err.Error()})
				failures = append(failures, err)
				continue
			}
			raw, err := readRoleFrame(mark.Data)
			if err != nil {
				audit.Evidence = append(audit.Evidence, withdrawalEvidence{State: withdrawalUnknown, LegacySequence: mark.Sequence, Reason: err.Error()})
				failures = append(failures, err)
				continue
			}
			// Only a listener-minted id can be a legacy mark; an ordinary kept copy is skipped before
			// its envelope is decoded.
			if _, _, minted := takenFrameOf(mark.MsgID, lane.role); !minted || !strings.HasPrefix(raw.envelope().DedupeKey, withdrawnFrameKeyPrefix) {
				continue
			}
			entry, err := legacyWithdrawalEvidence(ctx, client, mark, lane.role, audit.Cut)
			audit.Evidence = append(audit.Evidence, entry)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			if seen[entry.withdrawalSelection] {
				failures = append(failures, fmt.Errorf("multiple legacy marks name role %s's frame %d", entry.Role, entry.FrameSequence))
				continue
			}
			seen[entry.withdrawalSelection] = true
			if entry.State == withdrawalMissing {
				audit.Missing.Frames = append(audit.Missing.Frames, entry.withdrawalSelection)
			}
		}
	}
	// A complete audit classifies retained index records too. An orphan, malformed subject or
	// contradictory fact is not hidden merely because no legacy mark selected it.
	for next := uint64(1); next <= audit.Cut; {
		stored, err := nextStoredThrough(ctx, client, withdrawalIndexPrefix+">", next, audit.Cut)
		if errors.Is(err, nats.ErrMsgNotFound) {
			break
		}
		if err != nil {
			failures = append(failures, err)
			break
		}
		next = stored.Sequence + 1
		entry, err := indexedFactEvidence(ctx, client, stored)
		if err != nil {
			failures = append(failures, err)
		}
		if !seen[entry.withdrawalSelection] || err != nil {
			audit.Evidence = append(audit.Evidence, entry)
		}
	}
	end, err := client.JS().StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		failures = append(failures, err)
	} else if !end.Created.Equal(info.Created) {
		failures = append(failures, errors.New("notification stream was replaced during the audit"))
	}
	slices.SortFunc(audit.Missing.Frames, func(a, b withdrawalSelection) int {
		return cmp.Or(strings.Compare(a.Role, b.Role), cmp.Compare(a.FrameSequence, b.FrameSequence))
	})
	audit.Missing.Count = len(audit.Missing.Frames)
	audit.Complete = len(failures) == 0
	return audit, errors.Join(failures...)
}

// indexedFactEvidence classifies one retained index record against its original. A record that
// does not decode, or contradicts its original, is a conflict; an original the stream
// authoritatively no longer holds makes it obsolete, with no error; a read of the original that
// did not answer leaves it unknown.
func indexedFactEvidence(ctx context.Context, client *bus.Client, stored bus.StoredMessage) (withdrawalEvidence, error) {
	fact, err := decodeWithdrawalRecord(stored)
	entry := withdrawalEvidence{withdrawalSelection: withdrawalSelection{Role: fact.Role, FrameSequence: fact.FrameSequence}, IndexSequence: stored.Sequence, State: withdrawalIndexed}
	refuse := func(state withdrawalState, err error) (withdrawalEvidence, error) {
		entry.State, entry.Reason = state, err.Error()
		return entry, err
	}
	if err != nil {
		return refuse(withdrawalConflict, err)
	}
	original, err := nextStoredThrough(ctx, client, ">", fact.FrameSequence, fact.FrameSequence)
	if errors.Is(err, nats.ErrMsgNotFound) {
		entry.State, entry.Reason = withdrawalObsolete, obsoleteOriginal
		return entry, nil
	}
	if err != nil {
		return refuse(withdrawalUnknown, err)
	}
	if !strings.HasPrefix(original.Subject, contracts.AgentTopicPrefix) {
		return refuse(withdrawalConflict, errors.New("the withdrawal fact's original is not an agent frame"))
	}
	frame, err := readRoleFrame(original.Data)
	if err == nil {
		_, err = decodeWithdrawalFact(stored, frame.envelope(), frame.role, original.Sequence, original.Time)
	}
	if err != nil {
		return refuse(withdrawalConflict, err)
	}
	return entry, nil
}

func legacyWithdrawalEvidence(ctx context.Context, client *bus.Client, mark bus.StoredMessage, role string, cut uint64) (withdrawalEvidence, error) {
	entry := withdrawalEvidence{withdrawalSelection: withdrawalSelection{Role: role}, LegacySequence: mark.Sequence, legacySubject: mark.Subject, State: withdrawalUnknown}
	fail := func(err error) (withdrawalEvidence, error) { entry.Reason = err.Error(); return entry, err }
	raw, err := readRoleFrame(mark.Data)
	if err != nil {
		return fail(err)
	}
	item := raw.envelope()
	key, seq, valid := takenFrameOf(mark.MsgID, role)
	entry.FrameSequence = seq
	if !valid || !isWithdrawnFrame(item.DedupeKey, mark.MsgID, role) || raw.role != role || seq == 0 || seq >= mark.Sequence || seq > cut || item.EventID == "" || item.Payload != "" {
		return fail(fmt.Errorf("legacy mark %d has contradictory role/frame identity", mark.Sequence))
	}
	if _, err := withdrawalIndexSubject(role, seq); err != nil {
		return fail(err)
	}
	original, err := nextStoredThrough(ctx, client, ">", seq, seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		entry.State, entry.Reason = withdrawalObsolete, obsoleteOriginal
		return entry, nil
	}
	if err != nil {
		return fail(err)
	}
	frame, err := readRoleFrame(original.Data)
	if err != nil {
		return fail(err)
	}
	forwarded := frame.envelope()
	if !strings.HasPrefix(original.Subject, contracts.AgentTopicPrefix) || frame.role != role || forwarded.EventID != item.EventID || strings.TrimPrefix(forwarded.DedupeKey, contracts.RoleForwardDedupePrefix) != key {
		return fail(fmt.Errorf("legacy mark %d contradicts its stored original at %d", mark.Sequence, seq))
	}
	if !promptIndexEligible(forwarded, original.Time) {
		entry.State, entry.Reason = withdrawalOutOfScope, "the original is a kept forward or a legacy late frame, not a prompt withdrawal"
		return entry, nil
	}
	fact, err := withdrawalFactOf(forwarded, role, seq, original.Time)
	if err != nil {
		return fail(err)
	}
	fact.LegacyMark = mark.Sequence
	entry.fact, entry.forwarded = fact, forwarded
	subject, _ := withdrawalIndexSubject(role, seq)
	indexed, found, err := client.ExactStoredMessage(ctx, subject)
	if err != nil {
		return fail(err)
	}
	if !found {
		entry.State = withdrawalMissing
		return entry, nil
	}
	if _, err := decodeWithdrawalFact(indexed, forwarded, role, seq, original.Time); err != nil {
		entry.State = withdrawalConflict
		return fail(err)
	}
	entry.State, entry.IndexSequence = withdrawalIndexed, indexed.Sequence
	return entry, nil
}

func bootstrapWithdrawalIndex(ctx context.Context, client *bus.Client, set withdrawalWriteSet, publish func(context.Context, string, []byte, string) (bus.StoredAck, error)) (withdrawalAudit, error) {
	if err := validateWithdrawalWriteSet(set); err != nil {
		return withdrawalAudit{}, err
	}
	audit, err := auditWithdrawalIndex(ctx, client)
	if err != nil {
		return audit, err
	}
	selected := make([]withdrawalEvidence, 0, len(set.Frames))
	for _, frame := range set.Frames {
		at := slices.IndexFunc(audit.Evidence, func(e withdrawalEvidence) bool { return e.withdrawalSelection == frame && e.LegacySequence != 0 })
		if at < 0 || (audit.Evidence[at].State != withdrawalMissing && audit.Evidence[at].State != withdrawalIndexed) {
			return audit, fmt.Errorf("selected role %s's frame %d has no validated retained legacy withdrawal", frame.Role, frame.FrameSequence)
		}
		selected = append(selected, audit.Evidence[at])
	}
	for _, candidate := range selected {
		// Re-read both originals at their exact sequences immediately before this selected
		// write. An audit is evidence, never permission to write a different or new mark.
		mark, err := readStoredAt(ctx, client, candidate.legacySubject, candidate.LegacySequence)
		if err != nil {
			return audit, err
		}
		entry, err := legacyWithdrawalEvidence(ctx, client, mark, candidate.Role, audit.Cut)
		if err != nil {
			return audit, err
		}
		if entry.State == withdrawalIndexed {
			continue
		}
		if entry.State != withdrawalMissing || entry.fact != candidate.fact {
			return audit, errors.New("selected legacy withdrawal changed after the audit")
		}
		subject, _ := withdrawalIndexSubject(entry.Role, entry.FrameSequence)
		data, err := json.Marshal(entry.fact)
		if err != nil {
			return audit, err
		}
		ack, err := publish(ctx, subject, data, withdrawalFactMsgID(entry.fact))
		if err != nil {
			return audit, err
		}
		stored, err := readStoredAt(ctx, client, subject, ack.Sequence)
		if err != nil {
			return audit, err
		}
		if _, err := decodeWithdrawalFact(stored, entry.forwarded, entry.Role, entry.FrameSequence, entry.fact.StoredAt); err != nil {
			return audit, err
		}
		audit.Written = append(audit.Written, entry.withdrawalSelection)
	}
	final, err := auditWithdrawalIndex(ctx, client)
	final.Written = audit.Written
	return final, err
}
