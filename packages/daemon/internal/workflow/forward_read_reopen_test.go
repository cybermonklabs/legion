package workflow

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func reopensAt(head string, d time.Duration) intake.PullRequestOpened {
	return intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: head,
		UpdatedAt: firstConflictRead.Add(d), Reopened: true}
}

func TestAReopenAtAHeadPushedWhileClosedQueuesAForwardRead(t *testing.T) {
	t.Parallel()
	for _, planned := range []bool{false, true} {
		t.Run(fmt.Sprintf("own plan=%t", planned), func(t *testing.T) {
			t.Parallel()
			var pool *pgxpool.Pool
			task := plan.DefaultTask
			if planned {
				pool = plannedConflictIssue(t, phase.Merging, settledGreen("lint"), "implementer", "tester", "reviewer")
				task = "a"
			} else {
				pool = seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
			}
			confirmsConflict(t, pool)

			applyRefusingNothing(t, pool, readsAfter(10*time.Minute), closedAt(conflictHead, firstConflictRead.Add(10*time.Minute)))
			mark := lastOutboxID(t, pool)
			applyRefusingNothing(t, pool, readsAfter(20*time.Minute), reopensAt(forwardHead, 20*time.Minute))

			reopened := recordedPR(t, pool, "LEGION-208")
			if reopened.State != record.PullRequestOpen || reopened.HeadSHA != forwardHead || reopened.ConflictingHead != "" {
				t.Fatalf("reopened pull request = %s at %s with conflict %q; want open at %s with no recorded conflict",
					reopened.State, reopened.HeadSHA, reopened.ConflictingHead, forwardHead)
			}
			read := reopened.ForwardRead
			if read == nil || read.ID == "" {
				t.Fatalf("after the reopen at %s the record's forward read is %+v, want a pending forward-merge read", forwardHead, read)
			}
			wantRead := record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{
				ID: read.ID, Generation: 1, Task: task, Repo: "sjawhar/legion", Number: 42, BaseBranch: "main", Head: forwardHead,
			}}
			if !reflect.DeepEqual(*read, wantRead) {
				t.Errorf("after the reopen at %s the record's forward read is %+v, want %+v", forwardHead, read, wantRead)
			}
			var queuedReads []record.ForwardMergeRead
			for _, payload := range payloadsSince(t, pool, mark) {
				if queued, ok := payload.(record.ForwardMergeRead); ok {
					queuedReads = append(queuedReads, queued)
				}
			}
			if !reflect.DeepEqual(queuedReads, []record.ForwardMergeRead{read.ForwardMergeRead}) {
				t.Fatalf("the reopen queued forward reads %+v, want its pending read %+v", queuedReads, read.ForwardMergeRead)
			}
			if !forwardReadOwed(t, pool, read.ForwardMergeRead) {
				t.Error("the reopened pull request's pending forward-merge read is not owed")
			}

			answer := dispatch.ForwardMergeAnswer{Read: false, To: forwardHead, Reason: "no authoritative approved head"}
			mark = lastOutboxID(t, pool)
			applyRefusingNothing(t, pool, readsAfter(21*time.Minute), intake.ForwardMergeComputed{
				Issue: "LEGION-208", Read: read.ForwardMergeRead, Answer: answer,
			})
			wantRead.Answer = &answer
			if stored := recordedPR(t, pool, "LEGION-208").ForwardRead; stored == nil || !reflect.DeepEqual(*stored, wantRead) {
				t.Fatalf("the reopened forward-merge read = %+v, want its computed answer recorded as %+v", stored, wantRead)
			}
			if forwardReadOwed(t, pool, read.ForwardMergeRead) {
				t.Error("the reopened pull request still owes its answered forward-merge read")
			}
			if payloads := payloadsSince(t, pool, mark); len(payloads) != 0 {
				t.Fatalf("the reopened forward-merge answer queued %#v, want no outbox row", payloads)
			}
		})
	}
}
