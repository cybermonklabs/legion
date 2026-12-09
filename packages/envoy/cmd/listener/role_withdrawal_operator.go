package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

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

type withdrawalEvidence struct {
	withdrawalSelection
	State          string `json:"state"`
	LegacySequence uint64 `json:"legacy_sequence,omitempty"`
	IndexSequence  uint64 `json:"index_sequence,omitempty"`
	Reason         string `json:"reason,omitempty"`
	fact           withdrawalFact
	original       bus.StoredMessage
	mark           bus.StoredMessage
}

type withdrawalAudit struct {
	Complete bool                  `json:"complete"`
	Stream   string                `json:"stream"`
	StreamID string                `json:"stream_id"`
	Cut      uint64                `json:"cut"`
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
		publish := func(ctx context.Context, subject string, data []byte, msgID string) (bus.StoredAck, error) {
			// The read before this write is not a lock. Refuse a fact another writer placed
			// since it, even one written under a different id, rather than overwriting it.
			ack, err := client.JS().Publish(subject, data, nats.MsgId(msgID), nats.ExpectLastSequencePerSubject(0), nats.Context(ctx))
			if err != nil {
				return bus.StoredAck{}, err
			}
			return bus.StoredAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate}, nil
		}
		audit, err = bootstrapWithdrawalIndex(context.Background(), client, set, publish)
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
	audit.StreamID, audit.Cut = info.Created.UTC().Format("2006-01-02T15:04:05.999999999Z07:00"), info.State.LastSeq
	seen := map[withdrawalSelection]bool{}
	var failures []error
	for next := uint64(1); next <= audit.Cut; {
		mark, err := client.NextStoredMessage(ctx, bus.KeptRoleSubject(">"), next)
		if errors.Is(err, nats.ErrMsgNotFound) {
			break
		}
		if err != nil {
			failures = append(failures, err)
			break
		}
		if mark.Sequence > audit.Cut {
			break
		}
		next = mark.Sequence + 1
		role := strings.TrimPrefix(mark.Subject, bus.KeptRoleSubjectPrefix)
		raw, err := readRoleFrame(mark.Data)
		if err != nil {
			audit.Evidence = append(audit.Evidence, withdrawalEvidence{State: "unknown", LegacySequence: mark.Sequence, Reason: err.Error()})
			failures = append(failures, err)
			continue
		}
		item := raw.envelope()
		if !strings.HasPrefix(item.DedupeKey, withdrawnFrameKeyPrefix) {
			continue
		}
		entry, err := legacyWithdrawalEvidence(ctx, client, mark, role, audit.Cut)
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
		if entry.State == "missing" {
			audit.Missing.Frames = append(audit.Missing.Frames, entry.withdrawalSelection)
		}
	}
	// A complete audit classifies retained index records too. An orphan, malformed subject or
	// contradictory fact is not hidden merely because no legacy mark selected it.
	for next := uint64(1); next <= audit.Cut; {
		stored, err := client.NextStoredMessage(ctx, withdrawalIndexPrefix+">", next)
		if errors.Is(err, nats.ErrMsgNotFound) {
			break
		}
		if err != nil {
			failures = append(failures, err)
			break
		}
		if stored.Sequence > audit.Cut {
			break
		}
		next = stored.Sequence + 1
		var fact withdrawalFact
		err = json.Unmarshal(stored.Data, &fact)
		entry := withdrawalEvidence{withdrawalSelection: withdrawalSelection{Role: fact.Role, FrameSequence: fact.FrameSequence}, IndexSequence: stored.Sequence, State: "indexed"}
		if err == nil {
			var original bus.StoredMessage
			original, err = readStoredAt(ctx, client, ">", fact.FrameSequence)
			if err == nil {
				var frame roleFrame
				frame, err = readRoleFrame(original.Data)
				if err == nil {
					_, err = decodeWithdrawalFact(stored, frame.envelope(), frame.role, original.Sequence, original.Time)
				}
			}
		}
		if err != nil {
			entry.State, entry.Reason = "conflict", err.Error()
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
		if a.Role != b.Role {
			return strings.Compare(a.Role, b.Role)
		}
		if a.FrameSequence < b.FrameSequence {
			return -1
		}
		if a.FrameSequence > b.FrameSequence {
			return 1
		}
		return 0
	})
	audit.Missing.Count = len(audit.Missing.Frames)
	audit.Complete = len(failures) == 0
	return audit, errors.Join(failures...)
}

func legacyWithdrawalEvidence(ctx context.Context, client *bus.Client, mark bus.StoredMessage, role string, cut uint64) (withdrawalEvidence, error) {
	entry := withdrawalEvidence{withdrawalSelection: withdrawalSelection{Role: role}, LegacySequence: mark.Sequence, State: "unknown", mark: mark}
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
	original, err := client.NextStoredMessage(ctx, ">", seq)
	if errors.Is(err, nats.ErrMsgNotFound) || (err == nil && original.Sequence > seq) {
		entry.State, entry.Reason = "obsolete", "validated past original sequence is authoritatively absent from the notification stream"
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
	fact, err := withdrawalFactOf(forwarded, role, seq, original.Time)
	if err != nil {
		return fail(err)
	}
	fact.LegacyMark = mark.Sequence
	entry.fact, entry.original = fact, original
	subject, _ := withdrawalIndexSubject(role, seq)
	indexed, found, err := client.ExactStoredMessage(ctx, subject)
	if err != nil {
		return fail(err)
	}
	if !found {
		entry.State = "missing"
		return entry, nil
	}
	if _, err := decodeWithdrawalFact(indexed, forwarded, role, seq, original.Time); err != nil {
		entry.State = "conflict"
		return fail(err)
	}
	entry.State, entry.IndexSequence = "indexed", indexed.Sequence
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
		if at < 0 || (audit.Evidence[at].State != "missing" && audit.Evidence[at].State != "indexed") {
			return audit, fmt.Errorf("selected role %s's frame %d has no validated retained legacy withdrawal", frame.Role, frame.FrameSequence)
		}
		selected = append(selected, audit.Evidence[at])
	}
	for _, candidate := range selected {
		// Re-read both originals at their exact sequences immediately before this selected
		// write. An audit is evidence, never permission to write a different or new mark.
		mark, err := readStoredAt(ctx, client, candidate.mark.Subject, candidate.LegacySequence)
		if err != nil {
			return audit, err
		}
		entry, err := legacyWithdrawalEvidence(ctx, client, mark, candidate.Role, audit.Cut)
		if err != nil {
			return audit, err
		}
		if entry.State == "indexed" {
			continue
		}
		if entry.State != "missing" || entry.fact != candidate.fact {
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
		original, err := readRoleFrame(entry.original.Data)
		if err != nil {
			return audit, err
		}
		if _, err := decodeWithdrawalFact(stored, original.envelope(), entry.Role, entry.FrameSequence, entry.original.Time); err != nil {
			return audit, err
		}
		audit.Written = append(audit.Written, entry.withdrawalSelection)
	}
	final, err := auditWithdrawalIndex(ctx, client)
	final.Written = audit.Written
	return final, err
}
