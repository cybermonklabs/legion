package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const declineWords = "The person chose not to answer this question. " +
	"Decide the next step without an answer. " +
	"Do not ask this question again unless the facts change. " +
	"Write in your work what you assumed."

func declineOf(ask string, seq int64, note string) intake.DispatchAskClosed {
	return intake.DispatchAskClosed{Key: "LEGION-208", Ask: ask, Kind: record.AskQuestion, State: "resolved",
		Decline: &record.AskDecline{Note: note, Words: declineWords}, Actor: askPerson, Mark: askSeq(seq)}
}

func replyOf(ask string, seq int64) intake.DispatchAskReply {
	return intake.DispatchAskReply{Key: "LEGION-208", Ask: ask, Kind: record.AskQuestion, Actor: askPerson, Mark: askSeq(seq)}
}

func declinedMirror(t *testing.T, pool *pgxpool.Pool, ask, note string) {
	t.Helper()
	row := mirroredAsk(t, pool, ask)
	if row == nil {
		t.Fatalf("the ask %s has no mirror row, want it declined with the note %q and Dispatch's own words", ask, note)
	}
	if row.Decline == nil || row.Decline.Note != note || row.Decline.Words != declineWords {
		t.Fatalf("the mirror row of %s records the decline %+v, want the note %q and Dispatch's own words", ask, row.Decline, note)
	}
}

func resumeAnsweredRoot(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
	t.Helper()
	if root.Awaiting == nil {
		t.Fatalf("%s holds no wait to resume from", root.Key)
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return testEngine(config.DesignGateRootIssues, nil).ResumeAwaitedRoot(ctx, tx, root, *root.Awaiting)
	}); err != nil {
		t.Fatalf("resume the answered root %s: %v", root.Key, err)
	}
}

func architectSession(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var session string
	if err := pool.QueryRow(context.Background(), `select session from claims where issue = $1 and role = 'architect'`, key).Scan(&session); err != nil {
		t.Fatalf("read the architect's claim of %s: %v", key, err)
	}
	return session
}

func resumeTaskOf(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	starts := superviseRowsOf(t, pool, key, "start")
	if len(starts) != 1 {
		t.Fatalf("%s queued %d starts, want the one resume of its architect", key, len(starts))
	}
	if starts[0].Role != claim.RoleArchitect || starts[0].Tree != key || starts[0].Generation != 1 || starts[0].Awaiting == nil || starts[0].Task != "" {
		t.Fatalf("the resume = %+v, want a start of %s's architect at generation 1 carrying the wait it answers and no text", starts[0], key)
	}
	if got := architectSession(t, pool, key); got != askArchitect.ID {
		t.Fatalf("the architect's claim holds session %q, want the resume to reach the session it was already running in, %q", got, askArchitect.ID)
	}
	return renderedResume(t, pool, key, *starts[0].Awaiting)
}

func renderedResume(t *testing.T, pool *pgxpool.Pool, key string, waiting record.Awaiting) string {
	t.Helper()
	var task string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		task, err = ResumeAwaitedRootTask(context.Background(), tx, record.NewStore(), key, waiting, config.DesignGateRootIssues.Steps())
		return err
	})
	return task
}

func namesTheDecline(t *testing.T, task, key, ask, note string) {
	t.Helper()
	want := "A person declined to answer your ask " + ask + " on " + key + ". " + declineWords
	if note != "" {
		want += fmt.Sprintf(" Their note: %q", note)
	}
	if !strings.HasPrefix(task, want) {
		t.Fatalf("the resume task is %q, want it to open with %q", task, want)
	}
	if note == "" && strings.Contains(task, "Their note") {
		t.Fatalf("the resume task is %q, want no note at all for a decline the person wrote none with", task)
	}
}

func namesTheReply(t *testing.T, task, key, ask, note string) {
	t.Helper()
	want := "A person answered or replied in the thread of ask " + ask + " on " + key + "; read that thread."
	if !strings.HasPrefix(task, want) {
		t.Fatalf("the resume task is %q, want it to open with %q", task, want)
	}
	for _, ofTheDecline := range []string{"declined", declineWords, note} {
		if strings.Contains(task, ofTheDecline) {
			t.Fatalf("the resume task is %q, want nothing of the earlier decline in it (%q)", task, ofTheDecline)
		}
	}
}

func seedDeclaredRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	root := askRoot()
	root.HandedOver = true
	seedIssue(t, pool, root)
	seedArchitectWorking(t, pool, root)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Date(2026, 9, 22, 22, 0, 0, 0, time.UTC)})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().Declare(context.Background(), tx, root.Key,
			record.EventMark{Seq: 5, At: time.Date(2026, 9, 22, 23, 0, 0, 0, time.UTC)})
	})
}

func awaitingGateRoot(since int64) record.Issue {
	root := askRoot()
	root.Phase, root.HandedOver = phase.AwaitingPerson, true
	root.Awaiting = &record.Awaiting{GateVersion: 2, Artifact: gateDoc, Since: record.EventMark{Seq: since}}
	return root
}

func TestAPersonsDeclineStartsTheWaitingRootAndNamesTheDecline(t *testing.T) {
	t.Parallel()
	const note = "The vendor owns that date; I do not."

	t.Run("a root waiting on the question a person declines", func(t *testing.T) {
		pool, apply := askRig(t)
		root := awaitingRoot(3)
		root.HandedOver = true
		seedAt(t, pool, root, phase.AwaitingPerson)
		seedArchitectWorking(t, pool, root)
		seedQuestion(t, pool, "ask-q", 4)

		apply("declined", declineOf("ask-q", 8, note))

		answered := recordedRoot(t, pool)
		awaiting := answered.Awaiting
		if awaiting == nil || awaiting.AnsweredAt == nil || awaiting.AnsweredBy != record.AnsweredByDecline || awaiting.AnsweredDetail != "ask-q" {
			t.Fatalf("awaiting = %+v, want the wait answered by the person's decline of ask-q", awaiting)
		}
		if got := string(awaiting.AnsweredBy); got != "declined" {
			t.Fatalf("the state would read answeredBy %q, want declined", got)
		}
		declinedMirror(t, pool, "ask-q", note)

		resumeAnsweredRoot(t, pool, answered)
		namesTheDecline(t, resumeTaskOf(t, pool, "LEGION-208"), "LEGION-208", "ask-q", note)
	})

	t.Run("a root whose decline arrives before the pass that would start its wait", func(t *testing.T) {
		pool, apply := askRig(t)
		seedDeclaredRoot(t, pool)
		seedQuestion(t, pool, "ask-q", 4)
		seedRequestWithThePerson(t, pool, "LEGION-208", gateDoc, 5)

		apply("declined", declineOf("ask-q", 8, note))
		if awaiting := recordedRoot(t, pool).Awaiting; awaiting != nil {
			t.Fatalf("awaiting = %+v, want no wait: the decline arrived while the root was still admitted", awaiting)
		}
		declinedMirror(t, pool, "ask-q", note)

		if entered := reconcileRoots(t, pool, "LEGION-208"); len(entered) != 0 {
			t.Fatalf("the pass put %v into the wait, want the architect told where it stands instead", entered)
		}
		told := recordedRoot(t, pool)
		if told.Phase != phase.Admitted || told.Awaiting != nil {
			t.Fatalf("the root = %s with awaiting %+v, want it left admitted with the answer written on no issue row", told.Phase, told.Awaiting)
		}
		namesTheDecline(t, resumeTaskOf(t, pool, "LEGION-208"), "LEGION-208", "ask-q", note)
	})

	t.Run("a root waiting on its approval request while a person declines a question", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			drive func(*testing.T, *pgxpool.Pool, func(string, intake.Fact))
		}{
			{name: "with the event in hand", drive: func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact)) {
				root := awaitingGateRoot(3)
				seedAt(t, pool, root, phase.AwaitingPerson)
				seedArchitectWorking(t, pool, root)
				apply("declined", declineOf("ask-other", 8, ""))
				awaiting := recordedRoot(t, pool).Awaiting
				if awaiting == nil || awaiting.AnsweredBy != record.AnsweredByDecline || awaiting.AnsweredDetail != "ask-other" ||
					awaiting.Ask != "" || awaiting.GateVersion != 2 || awaiting.Artifact != gateDoc {
					t.Fatalf("awaiting = %+v, want the wait on the approval request of %s version 2 answered by the decline of ask-other", awaiting, gateDoc)
				}
				resumeAnsweredRoot(t, pool, recordedRoot(t, pool))
			}},
			{name: "through the mirror", drive: func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact)) {
				seedDeclaredRoot(t, pool)
				apply("declined", declineOf("ask-other", 8, ""))
				if entered := reconcileRoots(t, pool, "LEGION-208"); len(entered) != 0 {
					t.Fatalf("the pass put %v into the wait, want the architect told where it stands instead", entered)
				}
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pool, apply := askRig(t)
				seedRequestWithThePerson(t, pool, "LEGION-208", gateDoc, 4)
				seedQuestion(t, pool, "ask-other", 5)

				tc.drive(t, pool, apply)

				declinedMirror(t, pool, "ask-other", "")
				namesTheDecline(t, resumeTaskOf(t, pool, "LEGION-208"), "LEGION-208", "ask-other", "")
			})
		}
	})

	t.Run("a person's reply after their own decline answers the next wait as a reply", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			drive func(*testing.T, *pgxpool.Pool, func(string, intake.Fact))
		}{
			{name: "with the event in hand", drive: func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact)) {
				root := awaitingGateRoot(3)
				seedAt(t, pool, root, phase.AwaitingPerson)
				seedArchitectWorking(t, pool, root)
				apply("declined", declineOf("ask-q", 8, note))
				seedAt(t, pool, awaitingGateRoot(9), phase.AwaitingPerson)

				apply("replied", replyOf("ask-q", 10))

				awaiting := recordedRoot(t, pool).Awaiting
				if awaiting == nil || awaiting.AnsweredAt == nil || awaiting.AnsweredBy != record.AnsweredByReply ||
					awaiting.AnsweredDetail != "ask-q" || awaiting.GateVersion != 2 || awaiting.Since.Seq != 9 {
					t.Fatalf("awaiting = %+v, want the next wait, on the approval request from 9, answered by the person's reply in ask-q's thread", awaiting)
				}
				resumeAnsweredRoot(t, pool, recordedRoot(t, pool))
			}},
			{name: "through the mirror", drive: func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact)) {
				seedDeclaredRoot(t, pool)
				apply("declined", declineOf("ask-q", 8, note))
				apply("replied", replyOf("ask-q", 10))
				if entered := reconcileRoots(t, pool, "LEGION-208"); len(entered) != 0 {
					t.Fatalf("the pass put %v into the wait, want the architect told where it stands instead", entered)
				}
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pool, apply := askRig(t)
				seedQuestion(t, pool, "ask-q", 4)
				seedRequestWithThePerson(t, pool, "LEGION-208", gateDoc, 5)

				tc.drive(t, pool, apply)

				declinedMirror(t, pool, "ask-q", note)
				namesTheReply(t, resumeTaskOf(t, pool, "LEGION-208"), "LEGION-208", "ask-q", note)
			})
		}
	})
}
