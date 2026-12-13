package writerhold

import (
	"context"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/streamset"
)

// ChangeKind is what a held command did to one protected stream.
type ChangeKind string

// The three things a command can have done to a protected stream.
const (
	// ChangeKept is a stream the command neither recreated nor restored; it may have written it.
	ChangeKept ChangeKind = "kept"
	// ChangeRecreated is a stream the command created: deleted and created again, or created
	// where step 1 recorded it absent.
	ChangeRecreated ChangeKind = "recreated"
	// ChangeRestored is a stream the command restored from an archive (STREAM.RESTORE).
	ChangeRestored ChangeKind = "restored"
)

// ArchiveState is the state of the archive a command restored a stream from, as the archive's own
// snapshot answer stated it and the command validated it before the restore: its last sequence and
// its message count. The message count is the one at the snapshot's start, which can exceed the
// records the archive holds, so the postcheck compares the last sequence alone and the restore's
// verification (Change.Verify) compares the records.
type ArchiveState struct {
	LastSeq  uint64 `json:"last_seq"`
	Messages uint64 `json:"messages"`
}

// Change is a held command's own account of one protected stream: what it did (Kind), how many
// writes it made to it (Writes: since step 1 for a kept stream, after its create for a recreated
// one), how many of those writes replaced a key the stream already held (Replaced: a KV put to a
// key there raises last_seq and leaves the message count, as a census barrier replaces an existing
// hold.barrier), and, for a restore, the archive's state (Archive), the stream's state the
// restore answered (Restored), whose last sequence must be the archive's, and the verification of
// the stream's records against the archive (Verify). Replaced is never more than Writes. A write
// whose answer was lost counts when the command read its own record or revision back: the command
// states it here, and the postcheck does not guess. A kept destination of a declared consumer
// source also stores the source's copies: the postcheck counts those itself (copies), from the
// drain proof's baseline that step 1's reading carries, and no command states them.
//
// A restored stream takes no write: its records are verified one for one against its archive, and
// a write after the restore is a record the archive lacks. Verify is the verifier the command began
// when the restore returned (infra/internal/restoreverify's Verifier.Verify), run again by the
// postcheck. It answers the STREAM.INFO reading it took after its snapshot's last chunk, which the
// postcheck reads in place of a reading of its own, or the verification's failure, which ends the
// postcheck. writerhold calls it and builds no archive reader itself.
type Change struct {
	Kind     ChangeKind
	Writes   uint64
	Replaced uint64
	Archive  ArchiveState
	Restored ArchiveState
	Verify   func(context.Context) (streamset.Info, error)
	// copies is the postcheck's own count of the verified source copies a kept destination
	// stores after step 1 (countSourceCopies), which compare adds to Writes.
	copies uint64
}

// Postcheck is the postcheck of a held command, per stream incarnation and per operation, on nc,
// the command's connection under the held grant, after its last mutation. It
// reads by name again every protected stream the preflight reads (streamset.HoldStreams), and
// every other stream step 1 read, the extra streams the held grant alone reads
// (heldStreamNames), and compares each with step1, the readings taken before the command's change
// (a held command's own, RunHeld's), through changes, the command's account of each stream it
// changed (a stream changes does not name was kept with no write):
//   - a kept stream keeps its `created`, its `last_seq` is step 1's plus the command's writes
//     and independently verified source copies; when either is positive, its message count is
//     step 1's plus those writes and copies less the writes that replaced a key (Replaced);
//   - a recreated stream has a `created` other than step 1's, and its `last_seq` is exactly the
//     command's writes;
//   - a restored stream's `created` is not compared, since no version keeps it the same way:
//     nats-server 2.15.1 snapshots in its V2 archive (stream.go:9477), whose restore
//     (stream_backup.go's RestoreStreamV2) sets a new one, while the V1 restore of 2.10.29 keeps
//     the archive's (stream.go:9622-9623). The command states no write to it, and its reading is
//     the one its verification (Change.Verify) took after the snapshot it compared with the
//     archive record for record; that reading's `last_seq`, and the one the restore answered
//     (Change.Restored), are the archive's. Its message count is not compared: expiry removes
//     records one at a time, and the verification found each record the archive requires;
//   - a stream step 1 found absent and the command did not create stays absent, and no other
//     stream is absent.
//
// Each present stream passes serverWriters again, with only the declared mailbox republish and
// consumer source admitted, and then the writer census runs again over the account, read again
// while its answer is not whole (wholeCensusIn). Both routes must still pass their disjointness
// checks. A kept destination whose step-1 reading carries the drain proof's baseline
// (readBeforeChange) must still name the baseline's epoch, and its origin, read once with the
// source's admission, must still be the baseline's incarnation; only then, and only when its
// `last_seq` exceeds step 1's plus the command's writes, does the postcheck read its records
// above step 1's and count the verified source copies (countSourceCopies). A reading with no
// baseline, the preflight's, gives no copy an account. Any other difference stops the command
// naming the stream. The readings, in protectedStreamNames' order and then in step 1's order
// for the streams outside it, are returned.
func Postcheck(ctx context.Context, nc *nats.Conn, step1 []StreamReading, changes map[string]Change) ([]StreamReading, error) {
	recorded := make(map[string]StreamReading, len(step1))
	names := protectedStreamNames(ctx)
	for _, reading := range step1 {
		recorded[reading.Name] = reading
		if !slices.Contains(names, reading.Name) {
			names = append(names, reading.Name)
		}
	}
	for name, change := range changes {
		if _, ok := recorded[name]; !ok {
			return nil, unknownf(StepPostcheck, nil, "the command states a change to %s, which step 1 did not read", name)
		}
		switch change.Kind {
		case ChangeKept, ChangeRecreated, ChangeRestored:
		default:
			return nil, unknownf(StepPostcheck, nil, "the command states change %q to %s, which is not kept, recreated or restored", change.Kind, name)
		}
		if change.Replaced > change.Writes {
			return nil, refusef(StepPostcheck, "the command states %d replaced keys of %s among its %d writes: a replaced key is one of the writes", change.Replaced, name, change.Writes)
		}
		if change.Kind != ChangeRestored {
			continue
		}
		if change.Verify == nil {
			return nil, refusef(StepPostcheck, "the command states it restored %s with no verification of its records against the archive: a restore is never taken unverified", name)
		}
		if change.Writes > 0 {
			return nil, refusef(StepPostcheck, "the command states %d writes to %s after its restore: a restored stream is verified record for record against its archive, which no write keeps", change.Writes, name)
		}
	}
	readings := make([]StreamReading, 0, len(names))
	var present []string
	for _, name := range names {
		was, ok := recorded[name]
		if !ok {
			return nil, unknownf(StepPostcheck, nil, "step 1 recorded no reading of %s", name)
		}
		change, stated := changes[name]
		if !stated {
			change = Change{Kind: ChangeKept}
		}
		var info streamset.Info
		found := true
		if change.Kind == ChangeRestored {
			var err error
			if info, err = change.Verify(ctx); err != nil {
				return nil, refusef(StepPostcheck, "%s, which the command restored, is not verified against its archive: %v", name, err)
			}
			if info.Config.Name != name {
				return nil, refusef(StepPostcheck, "%s's verification answered a reading of stream %q", name, info.Config.Name)
			}
		} else {
			var err error
			if info, found, err = StreamInfo(ctx, nc, name); err != nil {
				return nil, unknownf(StepPostcheck, err, "STREAM.INFO of %s", name)
			}
		}
		if !found {
			if was.Absent && change.Kind == ChangeKept && change.Writes == 0 {
				readings = append(readings, StreamReading{Name: name, Absent: true})
				continue
			}
			return nil, refusef(StepPostcheck, "%s is absent after the command, which states it %s it with %d writes", name, change.Kind, change.Writes)
		}
		var baseline *sourceBaseline
		var row streamset.Stream
		if change.Kind == ChangeKept && was.source != nil {
			baseline = was.source
			row, _ = streamset.Find(streamDeclarations(ctx), name)
			if row.Source == nil {
				return nil, refusef(StepPostcheck, "%s carries the drain proof's baseline, and its row declares no consumer source", name)
			}
			epoch, findings := row.Source.JudgeSources(info.ConfigSources)
			if epoch != baseline.epoch {
				return nil, refusef(StepPostcheck, "%s's source from %s: the source's epoch is %d, and the drain proof before the change proved epoch %d",
					name, row.Source.Origin, epoch, baseline.epoch)
			}
			if len(findings) != 0 {
				return nil, refusef(StepPostcheck, "%s's source from %s no longer has the declared route of the drain proof's epoch %d", name, row.Source.Origin, baseline.epoch)
			}
		}
		if err := serverWriters(ctx, nc, StepPostcheck, info, baseline); err != nil {
			return nil, err
		}
		now := readingOf(info)
		if baseline != nil && now.Created.Equal(was.Created) && now.LastSeq > was.LastSeq+change.Writes {
			var err error
			if change.copies, err = countSourceCopies(ctx, nc, row, baseline, now.LastSeq); err != nil {
				return nil, err
			}
		}
		if err := compare(name, was, now, change); err != nil {
			return nil, err
		}
		readings = append(readings, now)
		present = append(present, name)
	}
	if err := wholeCensusIn(ctx, nc, StepPostcheck, present, nil, pause); err != nil {
		return nil, err
	}
	return readings, nil
}

// compare checks the command's sequence/write account, with the postcheck's own count of a kept
// source destination's verified copies (Change.copies). A restored stream's created is not
// compared with step 1: V2 restore sets a new one and V1 restore keeps the archive's. Its now is
// its verification's closing reading; both that reading and the restore answer must keep the
// archive's last sequence. Verification compares the records themselves.
func compare(name string, was, now StreamReading, change Change) error {
	switch change.Kind {
	case ChangeKept:
		if was.Absent {
			return refusef(StepPostcheck, "%s was absent at step 1 and is present after the command, which states it kept it", name)
		}
		if !now.Created.Equal(was.Created) {
			return refusef(StepPostcheck, "%s's created moved from %s to %s, and the command states it neither recreated nor restored it", name, was.Created, now.Created)
		}
		writes := change.Writes + change.copies
		copies := ""
		if change.copies > 0 && (now.LastSeq != was.LastSeq+writes || now.Messages != was.Messages+writes-change.Replaced) {
			copies = fmt.Sprintf(" plus the postcheck's %d verified source copies", change.copies)
		}
		if now.LastSeq != was.LastSeq+writes {
			return refusef(StepPostcheck, "%s's last_seq is %d, and step 1's %d plus the command's %d writes%s is %d", name, now.LastSeq, was.LastSeq, change.Writes, copies, was.LastSeq+writes)
		}
		if writes > 0 && now.Messages != was.Messages+writes-change.Replaced {
			return refusef(StepPostcheck, "%s holds %d messages, and step 1's %d plus the command's %d writes%s less its %d replaced keys is %d",
				name, now.Messages, was.Messages, change.Writes, copies, change.Replaced, was.Messages+writes-change.Replaced)
		}
	case ChangeRecreated:
		if !was.Absent && now.Created.Equal(was.Created) {
			return refusef(StepPostcheck, "%s keeps step 1's created %s, and the command states it recreated it", name, was.Created)
		}
		if now.LastSeq != change.Writes {
			return refusef(StepPostcheck, "%s's last_seq is %d, and the command states %d writes to the stream it created", name, now.LastSeq, change.Writes)
		}
	case ChangeRestored:
		if change.Restored.LastSeq != change.Archive.LastSeq {
			return refusef(StepPostcheck, "%s's restore answered last_seq %d, and not the archive's %d: the restore lost or added sequences",
				name, change.Restored.LastSeq, change.Archive.LastSeq)
		}
		if now.LastSeq != change.Archive.LastSeq {
			return refusef(StepPostcheck, "%s's last_seq is %d at its verification's reading, and the archive's is %d: a write reached the restored stream", name, now.LastSeq, change.Archive.LastSeq)
		}
	}
	return nil
}
