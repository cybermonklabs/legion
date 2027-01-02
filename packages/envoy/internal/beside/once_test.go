package beside

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

const (
	onceDaemon = contracts.LegionDaemonSessionPrefix + "infra"
	onceIssue  = "INFRA-12"
	onceTask   = "implement"
	onceHead   = "89abcdef0123456789abcdef0123456789abcdef"
	otherHead  = "fedcba9876543210fedcba9876543210fedcba98"
)

type ciCopy struct {
	task, head, check, sender string
	plain                     bool
}

func ciFailure(head, check string) ciCopy {
	return ciCopy{task: onceTask, head: head, check: check, sender: onceDaemon}
}

func (c ciCopy) text() string {
	return fmt.Sprintf("The CI job for check %q failed for acme/widgets#41 at %s.", c.check, c.head)
}

func (c ciCopy) once() string {
	return fmt.Sprintf("legion.ci-failure/%s/%s/acme/widgets/%s/%s", onceIssue, c.task, c.head, c.check)
}

func (c ciCopy) payload() string {
	if c.plain {
		raw, _ := json.Marshal(c.text())
		return string(raw)
	}
	raw, _ := json.Marshal(map[string]any{
		"body": c.text(), "once": c.once(),
		"issue": onceIssue, "repository": "acme/widgets", "pull": 41, "head": c.head, "check": c.check, "task": c.task, "attempt": "a1",
	})
	return string(raw)
}

func (c ciCopy) envelope(id, key string) listenerwire.Envelope {
	return listenerwire.Envelope{
		EventID: id, DedupeKey: key, Source: "agent", SourceSession: c.sender, Topic: contracts.RoleTopicPrefix + legionsRole,
		IssuedAt: 1798606001456, Payload: c.payload(), PayloadSummary: c.text(),
	}
}

func (i *inbox) putIDs() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	var ids []string
	for _, m := range i.put {
		ids = append(ids, m.ID)
	}
	return ids
}

func (i *inbox) replied(words ...string) {
	i.t.Helper()
	testwait.Eventually(i.t, fmt.Sprintf("the replies %v", words), func() bool {
		i.mu.Lock()
		defer i.mu.Unlock()
		for _, word := range words {
			if !slices.Contains(i.replies, word) {
				return false
			}
		}
		return true
	})
}

func (i *inbox) refuse(id, reason string) {
	i.t.Helper()
	i.mu.Lock()
	settled := i.settle[id]
	i.mu.Unlock()
	require.NotNil(i.t, settled, "%s was never put in", id)
	settled(reason)
}

func TestASecondStoredCopyOfANoticeTheAgentHasIsConfirmedUnseen(t *testing.T) {
	t.Parallel()
	takenOver := contracts.TakeoverKeyPrefix + "first"
	for _, row := range []struct{ name, first, later string }{
		{"the takeover's copy comes first", takenOver, "task-ci:successor"},
		{"the daemon's copy comes first", "task-ci:successor", takenOver},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			names := filepath.Join(t.TempDir(), "names.jsonl")
			i := startMailWith(t, names)
			notice := ciFailure(onceHead, "build")
			i.Receive(frame(t, 1, notice.envelope("first", row.first)))
			i.waitPut("first")
			i.isSaved("first")
			i.replied("reply-1 done")
			i.Receive(frame(t, 2, notice.envelope("later", row.later)))
			i.replied("reply-2 received", "reply-2 done")
			require.Equal(t, []string{"first"}, i.putIDs())

			restarted := startMailWith(t, names)
			restarted.Receive(frame(t, 3, notice.envelope("after-restart", "task-ci:after-restart")))
			require.Empty(t, restarted.putIDs(), "a copy after a restart reached the agent")
			restarted.replied("reply-3 received", "reply-3 done")
		})
	}
}

func TestAMarkThatDidNotReachTheDiskIsWrittenByTheNextCopy(t *testing.T) {
	t.Parallel()
	names := filepath.Join(t.TempDir(), "names.jsonl")
	require.NoError(t, os.Mkdir(names, 0o700))
	i := startMailWith(t, names)
	notice := ciFailure(onceHead, "build")
	i.Receive(frame(t, 1, notice.envelope("first", "task-ci:first")))
	i.waitPut("first")
	i.isSaved("first")
	i.replied("reply-1 done")
	require.NoError(t, os.Remove(names))
	i.Receive(frame(t, 2, notice.envelope("second", "task-ci:second")))
	i.replied("reply-2 received", "reply-2 done")
	require.Equal(t, []string{"first"}, i.putIDs())

	restarted := startMailWith(t, names)
	restarted.Receive(frame(t, 3, notice.envelope("third", "task-ci:third")))
	require.Empty(t, restarted.putIDs(), "a copy after a restart reached the agent")
	restarted.replied("reply-3 received", "reply-3 done")
}

func TestASecondStoredCopyWaitsForTheFirstCopy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		first string
		shown []string
	}{
		{"which the agent gets", "", []string{"first"}},
		{"which the launcher refuses", "plan_mode", []string{"first", "second"}},
		{"which a rewind takes back", legionacp.ReasonTakenBack, []string{"first", "second"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			i := startMail(t)
			notice := ciFailure(onceHead, "build")
			i.Receive(frame(t, 1, notice.envelope("first", "task-ci:first")))
			i.waitPut("first")
			i.Receive(frame(t, 2, notice.envelope("second", "task-ci:second")))
			i.replied("reply-2 received")
			require.Equal(t, []string{"first"}, i.putIDs(), "the second copy did not wait")
			if row.first == "" {
				i.isSaved("first")
				i.replied("reply-1 done", "reply-2 done")
			} else {
				i.refuse("first", row.first)
				i.waitPut(row.shown...)
				i.isSaved("second")
				i.replied("reply-2 done")
			}
			require.Equal(t, row.shown, i.putIDs())
		})
	}
}

func TestACopyAfterAFirstCopyThatWasNotGivenIsShown(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	notice := ciFailure(onceHead, "build")
	i.Receive(frame(t, 1, notice.envelope("first", "task-ci:first")))
	i.waitPut("first")
	i.refuse("first", "program_died")
	i.replied("reply-1 done")
	i.Receive(frame(t, 2, notice.envelope("second", "task-ci:second")))
	i.waitPut("first", "second")
}

func TestOtherNoticesAreNotFolded(t *testing.T) {
	t.Parallel()
	first := ciFailure(onceHead, "build")
	otherTask := first
	otherTask.task = "review"
	otherSender := first
	otherSender.sender = contracts.LegionDaemonSessionPrefix + "other"
	plain := first
	plain.plain = true
	for name, later := range map[string]ciCopy{
		"another check":    ciFailure(onceHead, "lint"),
		"another revision": ciFailure(otherHead, "build"),
		"another task":     otherTask,
		"another sender":   otherSender,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startMail(t)
			i.Receive(frame(t, 1, first.envelope("first", "task-ci:first")))
			i.waitPut("first")
			i.isSaved("first")
			i.Receive(frame(t, 2, later.envelope("second", "task-ci:second")))
			i.waitPut("first", "second")
		})
	}
	t.Run("a notice without once", func(t *testing.T) {
		t.Parallel()
		i := startMail(t)
		i.Receive(frame(t, 1, plain.envelope("first", "task-ci:first")))
		i.waitPut("first")
		i.isSaved("first")
		i.Receive(frame(t, 2, plain.envelope("second", "task-ci:second")))
		i.waitPut("first", "second")
	})
	t.Run("a notice whose member is not named once", func(t *testing.T) {
		t.Parallel()
		i := startMail(t)
		named := func(id, key string) listenerwire.Envelope {
			e := first.envelope(id, key)
			e.Payload = strings.Replace(e.Payload, `"once":`, `"Once":`, 1)
			return e
		}
		i.Receive(frame(t, 1, named("first", "task-ci:first")))
		i.waitPut("first")
		i.isSaved("first")
		i.Receive(frame(t, 2, named("second", "task-ci:second")))
		i.waitPut("first", "second")
	})
}
