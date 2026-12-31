package writerhold

import (
	"context"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/streams"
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

// ArchiveState is the state of the archive a command restored a stream from, as the command proved
// it before the restore, or of the stream restored from it: its last sequence and its message count.
type ArchiveState struct {
	LastSeq  uint64 `json:"last_seq"`
	Messages uint64 `json:"messages"`
}

// Change is a held command's own account of one protected stream: what it did (Kind), how many
// writes it made to it (Writes: since step 1 for a kept stream, after its create for a recreated
// one, after the restore for a restored one), how many of those writes replaced a key the stream
// already held (Replaced: a KV put to a key there raises last_seq and leaves the message count, as
// a census barrier replaces an existing hold.barrier), and, for a restore, the archive's
// state (Archive), how many of the archive's messages the stream's age leaves at a time (Unexpired,
// nil for a stream with no age), and the stream's own reading taken right after the restore, before
// any write (Restored), which must be the archive's: the counts after the writes cannot tell a key
// the restore lost and the command wrote again from one the command replaced. Replaced is never more
// than Writes. A write whose answer was lost counts when the command read its own record or
// revision back: the command states it here, and the postcheck does not guess.
type Change struct {
	Kind      ChangeKind
	Writes    uint64
	Replaced  uint64
	Archive   ArchiveState
	Unexpired func(at time.Time) uint64
	Restored  ArchiveState

	// expired is how many of the archive's messages had passed the stream's age when the hub took
	// the reading that compare judges (Postcheck).
	expired uint64
}

// Postcheck is the postcheck of a held command, per stream incarnation and per operation, on nc,
// the command's connection under the held grant, after its last mutation. It
// reads every protected stream by name again and compares it with step1, the preflight's
// readings, through changes, the command's account of each stream it changed (a stream changes
// does not name was kept with no write):
//   - a kept stream keeps its `created`, its `last_seq` is step 1's plus the command's writes,
//     and when the command wrote to it, its message count is step 1's plus those writes less the
//     ones that replaced a key (Replaced);
//   - a recreated stream has a `created` other than step 1's, and its `last_seq` is exactly the
//     command's writes;
//   - a restored stream's `created` is not compared, since no version keeps it the same way:
//     nats-server 2.15.1 snapshots in its V2 archive (stream.go:9477), whose restore
//     (stream_backup.go's RestoreStreamV2) sets a new one, while the V1 restore of 2.10.29 keeps
//     the archive's (stream.go:9622-9623). Its reading right after the restore, before any write
//     (Change.Restored), must be the archive's, and from it its `last_seq` is that reading's plus
//     the command's writes, and its message count that reading's plus those writes less the ones
//     that replaced a key (Replaced). In both readings, messages that have passed the stream's age
//     by the hub's clock (Change.Unexpired) may be missing, since the hub removes them by itself;
//   - a stream step 1 found absent and the command did not create stays absent, and no other
//     stream is absent (AbsentStreams).
//
// A stream that the hub lists and that answers `stream not found` is read again until
// streamInfoWithin has passed, which is UNKNOWN.
//
// Each present stream must again show no sources, no mirror, no republish, no subject transform
// and allow_msg_schedules false, and then the writer census runs again over the account, read
// again while its answer is not whole, as the hold's own census is (wholeCensusIn). Any other
// difference stops the command naming the stream. The readings, in streamset.HoldStreams' order,
// are returned.
func Postcheck(ctx context.Context, nc *nats.Conn, step1 []StreamReading, changes map[string]Change) ([]StreamReading, error) {
	recorded := make(map[string]StreamReading, len(step1))
	for _, reading := range step1 {
		recorded[reading.Name] = reading
	}
	names := streamset.HoldStreams()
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
	}
	for _, name := range names {
		if _, ok := recorded[name]; !ok {
			return nil, unknownf(StepPostcheck, nil, "step 1 recorded no reading of %s", name)
		}
	}
	mayBeAbsent := func(name string) bool {
		change, stated := changes[name]
		return recorded[name].Absent && (!stated || change.Kind == ChangeKept && change.Writes == 0)
	}
	absent, err := absentAfter(ctx, nc, names, mayBeAbsent)
	if err != nil {
		return nil, err
	}
	readings := make([]StreamReading, 0, len(names))
	var present []string
	for _, name := range names {
		was := recorded[name]
		change, stated := changes[name]
		if !stated {
			change = Change{Kind: ChangeKept}
		}
		if slices.Contains(absent, name) {
			if mayBeAbsent(name) {
				readings = append(readings, StreamReading{Name: name, Absent: true})
				continue
			}
			return nil, refusef(StepPostcheck, "%s is absent after the command, which states it %s it with %d writes", name, change.Kind, change.Writes)
		}
		info, err := listedInfo(ctx, nc, name)
		if err != nil {
			return nil, unknownf(StepPostcheck, err, "STREAM.INFO of %s", name)
		}
		if err := serverWriters(StepPostcheck, info); err != nil {
			return nil, err
		}
		now := readingOf(info)
		if change.Unexpired != nil {
			change.expired = change.Archive.Messages - change.Unexpired(info.Taken)
		}
		if err := compare(name, was, now, change); err != nil {
			return nil, err
		}
		readings = append(readings, now)
		present = append(present, name)
	}
	if err := wholeCensusIn(ctx, nc, StepPostcheck, streams.RequestWait, present, nil, pause); err != nil {
		return nil, err
	}
	return readings, nil
}

// absentAfter are those of names that the hub does not have after a command. A listing right after a
// command made a stream can still lack it, so while the names leave out a stream that mayBeAbsent does
// not allow, they are read again until streamInfoWithin. A read that ends without an answer is its
// error, never the listing before it.
func absentAfter(ctx context.Context, nc *nats.Conn, names []string, mayBeAbsent func(string) bool) ([]string, error) {
	end := time.Now().Add(streamInfoWithin)
	within, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	for {
		absent, err := AbsentStreams(within, nc, StepPostcheck, names, nil)
		if err != nil || !slices.ContainsFunc(absent, func(name string) bool { return !mayBeAbsent(name) }) {
			return absent, err
		}
		select {
		case <-within.Done():
		case <-time.After(restartPoll):
		}
		if ctx.Err() == nil && !time.Now().Before(end) {
			return absent, nil
		}
	}
}

// compare refuses a stream whose reading after the command, now, is not what step 1's reading,
// was, and the command's change make it. A restored stream's created is not compared: nats-server
// 2.15.1 gives a restored stream a new created and 2.10.29 keeps the archive's
// (TestHoldThePostcheck), so its last_seq and messages against the archive's are the check, less at
// most the messages whose age has passed (Change.expired).
func compare(name string, was, now StreamReading, change Change) error {
	switch change.Kind {
	case ChangeKept:
		if was.Absent {
			return refusef(StepPostcheck, "%s was absent at step 1 and is present after the command, which states it kept it", name)
		}
		if !now.Created.Equal(was.Created) {
			return refusef(StepPostcheck, "%s's created moved from %s to %s, and the command states it neither recreated nor restored it", name, was.Created, now.Created)
		}
		if now.LastSeq != was.LastSeq+change.Writes {
			return refusef(StepPostcheck, "%s's last_seq is %d, and step 1's %d plus the command's %d writes is %d", name, now.LastSeq, was.LastSeq, change.Writes, was.LastSeq+change.Writes)
		}
		if change.Writes > 0 && now.Messages != was.Messages+change.Writes-change.Replaced {
			return refusef(StepPostcheck, "%s holds %d messages, and step 1's %d plus the command's %d writes less its %d replaced keys is %d",
				name, now.Messages, was.Messages, change.Writes, change.Replaced, was.Messages+change.Writes-change.Replaced)
		}
	case ChangeRecreated:
		if !was.Absent && now.Created.Equal(was.Created) {
			return refusef(StepPostcheck, "%s keeps step 1's created %s, and the command states it recreated it", name, was.Created)
		}
		if now.LastSeq != change.Writes {
			return refusef(StepPostcheck, "%s's last_seq is %d, and the command states %d writes to the stream it created", name, now.LastSeq, change.Writes)
		}
	case ChangeRestored:
		restored, least := change.Restored, change.Archive.Messages-change.expired
		if restored.LastSeq != change.Archive.LastSeq || restored.Messages > change.Archive.Messages || restored.Messages < least {
			return refusef(StepPostcheck, "%s held %d messages to seq %d right after the restore, and not the archive's %d messages to seq %d, of which %d have passed its age: the restore lost or added messages",
				name, restored.Messages, restored.LastSeq, change.Archive.Messages, change.Archive.LastSeq, change.expired)
		}
		if now.LastSeq != restored.LastSeq+change.Writes {
			return refusef(StepPostcheck, "%s's last_seq is %d, and its %d right after the restore plus the command's %d writes after it is %d", name, now.LastSeq, restored.LastSeq, change.Writes, restored.LastSeq+change.Writes)
		}
		written := change.Writes - change.Replaced
		if now.Messages > restored.Messages+written || now.Messages < least+written {
			return refusef(StepPostcheck, "%s holds %d messages, and its %d right after the restore plus the command's %d writes after it less its %d replaced keys is %d, of which at most %d have passed its age",
				name, now.Messages, restored.Messages, change.Writes, change.Replaced, restored.Messages+written, change.expired)
		}
	}
	return nil
}
