package writerhold

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/streamset"
)

// A restored stream's counts after a write cannot tell a key the restore lost and the command
// wrote again from a key the command replaced, so a restored stream takes no write: the command
// states none, and its verification (Change.Verify) compares its records one for one with its
// archive. A change that states writes to a restored stream, two of them one replacing a key, is
// refused before any stream is read or any verification runs (Postcheck is given no connection).
// The record comparison that finds a key the restore lost is the verifier's own
// (infra/internal/restoreverify, TestARestoreThatLostAKeyFailsAndStaysFailed). Control: the same
// restore stating no write passes compare at the archive's last_seq.
func TestThePostcheckRefusesAWriteToARestoredStream(t *testing.T) {
	archive := ArchiveState{LastSeq: 2, Messages: 2}
	step1 := []StreamReading{{Name: "KV_envoy_roles", Created: time.Unix(1, 0), LastSeq: 2, Messages: 2}}
	verify := func(context.Context) (streamset.Info, error) {
		t.Fatal("the postcheck verified a restore whose change it must refuse first")
		return streamset.Info{}, nil
	}
	changes := map[string]Change{"KV_envoy_roles": {Kind: ChangeRestored, Writes: 2, Replaced: 1, Archive: archive, Restored: archive, Verify: verify}}
	_, err := Postcheck(context.Background(), nil, step1, changes)
	requireRefusal(t, err, StepPostcheck, "KV_envoy_roles", "2 writes", "after its restore")

	now := StreamReading{Name: "KV_envoy_roles", Created: time.Unix(2, 0), LastSeq: 2, Messages: 2}
	require.NoError(t, compare(now.Name, step1[0], now, Change{Kind: ChangeRestored, Archive: archive, Restored: archive, Verify: verify}),
		"control: the restore with no write")
}

// A restored stream's change must carry its verification: one that states the archive and the
// restore's answer and no Verify is refused before any stream is read, so a caller that forgets
// the verifier fails closed. Control: the postcheck refuses it with no connection to read on.
func TestThePostcheckRefusesARestoreWithNoVerification(t *testing.T) {
	archive := ArchiveState{LastSeq: 2, Messages: 2}
	step1 := []StreamReading{{Name: "KV_envoy_roles", Created: time.Unix(1, 0), LastSeq: 2, Messages: 2}}
	_, err := Postcheck(context.Background(), nil, step1, map[string]Change{"KV_envoy_roles": {Kind: ChangeRestored, Archive: archive, Restored: archive}})
	requireRefusal(t, err, StepPostcheck, "KV_envoy_roles", "no verification of its records")
}

// A restored stream's change must state the last sequence its restore answered: one that states
// the archive and no answer (a zero reading for an archive that holds messages) is refused, so a
// caller that forgets it fails closed, and so is one whose restore answered another last sequence.
// Control: the archive's own last sequence passes.
func TestThePostcheckRefusesARestoreWithNoReadingAfterIt(t *testing.T) {
	was := StreamReading{Name: "KV_roles", Created: time.Unix(1, 0), LastSeq: 2, Messages: 2}
	now := StreamReading{Name: "KV_roles", Created: time.Unix(2, 0), LastSeq: 2, Messages: 2}
	archive := ArchiveState{LastSeq: 2, Messages: 2}
	err := compare(now.Name, was, now, Change{Kind: ChangeRestored, Archive: archive})
	requireRefusal(t, err, StepPostcheck, "KV_roles", "restore answered last_seq 0, and not the archive's 2")
	err = compare(now.Name, was, now, Change{Kind: ChangeRestored, Archive: archive, Restored: ArchiveState{LastSeq: 3, Messages: 2}})
	requireRefusal(t, err, StepPostcheck, "KV_roles", "restore answered last_seq 3, and not the archive's 2")
	require.NoError(t, compare(now.Name, was, now, Change{Kind: ChangeRestored, Archive: archive, Restored: archive}), "control")
}

// A restored stream's message count is no check of the postcheck: the archive's count is the one
// at its snapshot's start, which can exceed the records it holds, and the server removes each
// expired record after the restore. A restored stream whose verification's reading holds 1 message
// to the archive's seq 2, its other record gone, passes compare; its verification found each record
// the archive requires. Control: the same reading at seq 3, a write after the restore, is refused.
func TestThePostcheckLeavesARestoredStreamsRecordsToItsVerification(t *testing.T) {
	was := StreamReading{Name: "KV_roles", Created: time.Unix(1, 0), LastSeq: 2, Messages: 2}
	archive := ArchiveState{LastSeq: 2, Messages: 2}
	change := Change{Kind: ChangeRestored, Archive: archive, Restored: ArchiveState{LastSeq: 2, Messages: 1}}
	now := StreamReading{Name: "KV_roles", Created: time.Unix(2, 0), LastSeq: 2, Messages: 1}
	require.NoError(t, compare(now.Name, was, now, change))
	now.LastSeq = 3
	requireRefusal(t, compare(now.Name, was, now, change), StepPostcheck, "KV_roles", "last_seq is 3 at its verification's reading, and the archive's is 2")
}

// A callback failure is terminal to this postcheck. The nil connection ensures that Postcheck
// cannot fall back to an unrelated STREAM.INFO after the failed content proof.
func TestThePostcheckDoesNotReadPastAFailedRestoreVerification(t *testing.T) {
	name := streamset.HoldStreams()[0]
	planted := errors.New("record sequence 2 body differs")
	calls := 0
	changes := map[string]Change{name: {Kind: ChangeRestored, Verify: func(context.Context) (streamset.Info, error) {
		calls++
		return streamset.Info{}, planted
	}}}
	_, err := Postcheck(context.Background(), nil, []StreamReading{{Name: name, Absent: true}}, changes)
	requireRefusal(t, err, StepPostcheck, name, planted.Error())
	require.Equal(t, 1, calls)
}
