package main

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAnExceptionAboutATakeoverCopyNamesTheMessagesOwnKey(t *testing.T) {
	t.Parallel()
	const role = "architect"
	const original = "legion.notice.ISSUE-1.0123456789abcdef"
	copied := contracts.Envelope{EventID: "evt-notice", Topic: contracts.RoleTopicPrefix + role, DedupeKey: takenFrameDedupeKey(original, "", 41)}
	stored := bus.StoredMessage{Subject: bus.KeptRoleSubject(role), MsgID: bus.TakenFrameMsgID(original, role, 41)}
	if got := takenFrameOriginal(copied, stored, role); got.DedupeKey != original || got.EventID != copied.EventID {
		t.Fatalf("the exception's envelope for a takeover copy = %+v, want the message's own key %q and the same event", got, original)
	}

	kept := contracts.Envelope{EventID: "evt-kept", Topic: contracts.RoleTopicPrefix + role, DedupeKey: original}
	if got := takenFrameOriginal(kept, stored, role); got.DedupeKey != original {
		t.Fatalf("control: a kept copy that is no takeover copy names %q, want its own key %q", got.DedupeKey, original)
	}
	stored.MsgID = "some-other-message-id"
	if got := takenFrameOriginal(copied, stored, role); got.DedupeKey != copied.DedupeKey {
		t.Fatalf("control: a copy whose message id names no frame names %q, want the copy's own key %q", got.DedupeKey, copied.DedupeKey)
	}
}

func TestATakeoverCopyIsClassifiedByItsOwnKeyAfterEveryMove(t *testing.T) {
	t.Parallel()
	const role = "architect"
	post := bus.DispatchPostEventID(listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c"})
	minted := regexp.MustCompile(contracts.MintedDedupeKeyPattern)
	for _, row := range []struct {
		name, key, sourceEventID string
		want                     bus.KeptCopyKind
	}{
		{"a copy of a publish-route frame for source dispatch that names no event is the listener's", bus.PublishDedupePrefix + "0123456789abcdef0123456789abcdef", "", bus.KeptCopyUnanswered},
		{"a copy of an event's frame under a mention's key is the outbox's", bus.PublishDedupePrefix + "0123456789abcdef0123456789abcdef", "42", bus.KeptCopyOutbox},
		{"a copy of a delivery the publish route kept is the delivery", bus.PublishDedupePrefix + "0123456789abcdef0123456789abcdef", post, bus.KeptCopyDispatchDelivery},
		{"control: a copy of an outbox frame is the outbox's", "dispatch-0123456789abcdef", "42", bus.KeptCopyOutbox},
	} {
		t.Run(row.name, func(t *testing.T) {
			once := contracts.Envelope{EventID: "evt", Source: "dispatch", SourceEventID: row.sourceEventID, Topic: contracts.RoleTopicPrefix + role, DedupeKey: takenFrameDedupeKey(row.key, "dispatch", 7)}
			twice := once
			twice.DedupeKey = takenFrameDedupeKey(once.DedupeKey, once.Source, 9)
			for move, copied := range []contracts.Envelope{once, twice} {
				if got := bus.ClassifyKeptCopy(copied); got != row.want {
					t.Fatalf("kind after takeover %d of key %q (copy key %q) = %d, want %d", move+1, row.key, copied.DedupeKey, got, row.want)
				}
				if strings.HasPrefix(row.key, bus.PublishDedupePrefix) {
					if !strings.HasPrefix(copied.DedupeKey, "publish.takeover.") || minted.MatchString(copied.DedupeKey) {
						t.Fatalf("copy key %q after takeover %d is not in the non-minted publish.takeover. form", copied.DedupeKey, move+1)
					}
				} else if !minted.MatchString(copied.DedupeKey) {
					t.Fatalf("copy key %q after takeover %d is not in the minted form", copied.DedupeKey, move+1)
				}
			}
		})
	}
}

//nolint:paralleltest // it writes and asserts on entries of the package variable takeoverUnrecordedWarnings (warn-old, warn-recent, warn-now).
func TestTheTakeoverWarningForgetsRolesItHasNotWarnedOfLately(t *testing.T) {
	w := &takeoverUnrecordedWarnings
	now := time.Now()
	w.mu.Lock()
	w.last["warn-old"], w.held["warn-old"] = now.Add(-takeoverWarningForget-time.Second), 3
	w.last["warn-recent"], w.held["warn-recent"] = now.Add(-time.Minute), 2
	w.mu.Unlock()
	t.Cleanup(func() {
		w.mu.Lock()
		for _, role := range []string{"warn-old", "warn-recent", "warn-now"} {
			delete(w.last, role)
			delete(w.held, role)
		}
		w.mu.Unlock()
	})

	warnTakeoverUnrecorded(logging.New("test"), now, "warn-now", "ses_claimant", errors.New("stream refused the record"))

	w.mu.Lock()
	defer w.mu.Unlock()
	if _, kept := w.last["warn-old"]; kept {
		t.Fatalf("the warning kept role warn-old, last warned of %s ago", takeoverWarningForget+time.Second)
	}
	if _, kept := w.held["warn-old"]; kept {
		t.Fatal("the warning kept the held-back count of role warn-old")
	}
	if _, kept := w.last["warn-recent"]; !kept || w.held["warn-recent"] != 2 {
		t.Fatalf("control: the warning forgot role warn-recent, last warned of a minute ago (held %d, want 2)", w.held["warn-recent"])
	}
	if _, kept := w.last["warn-now"]; !kept {
		t.Fatal("the warning did not record role warn-now, which it just warned of")
	}
}
