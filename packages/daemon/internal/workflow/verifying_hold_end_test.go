package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// When the last pull request that holds the close of an issue in verifying stops holding it, with
// no newer merge of the set, the checks are read again at once (dispatch://INFRA-5910 D4, D6;
// decision dispatch://INFRA-5910/comment/4247e846-a1ee-4a26-98d5-7ea34578bc64, part (b)): the read
// made while the pull request held the close opened no production check (openCheckAtRead), so a
// read due at the end of the hold is queued, and applying it opens the check of the snapshot's
// merge. LEGION-208, whose project checks production, enters verifying at its own #42's merge, and
// a person links acme/deploy#6990, open, which holds its close. A read of its checks passes every
// check and opens nothing. Two rows end the hold: the removal of the link, and the close of #6990
// without a merge, which the read of the issue's branch decides.
//
// The fault it catches: an end of the hold that only judges the close again (judgeVerifyingSet),
// under which the check opens at the next read something unrelated asks for, a day's tick or a
// result's event, and not at the end of the hold.
func TestAHoldThatEndsInVerifyingReadsTheChecksAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, rig *waitRig)
	}{
		{
			name: "the link of the holding pull request is removed",
			end: func(t *testing.T, rig *waitRig) {
				rig.fact(linksOf(waitRoot, 3, "testing"))
			},
		},
		{
			name: "the holding pull request closes unmerged",
			end: func(t *testing.T, rig *waitRig) {
				rig.fact(deployClosed)
				readBranches(t, rig.pool, rig.apply, waitRoot)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			rig.stands(waitRoot, phase.Verifying, "testing")
			rig.fact(linksOf(waitRoot, 2, "testing", deployLink))
			rig.fact(linkRead(waitRoot, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "legion/"+waitRoot))
			rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			if held := rig.stored(waitRoot).PullRequests; len(held) != 1 || held[0].Repo != deployLink.Repo || held[0].Number != deployLink.Number {
				t.Fatalf("premise: after a passing read the stored wait of %s holds the pull requests %+v, want %s alone", waitRoot, held, linkedPR)
			}
			if check := productionCheck(t, rig.pool, waitRoot); check != nil {
				t.Fatalf("premise: after a passing read while %s holds the close of %s its check = %+v, want none", linkedPR, waitRoot, check)
			}
			// The read the entry queued ran: the rows of the issue's reads are its executor's to finish.
			rig.ranOut(waitRoot, string(record.OutboxKindCloseRead))

			tc.end(t, rig)
			ended := rig.now
			rig.stands(waitRoot, phase.Verifying, "testing")
			if held := rig.stored(waitRoot).PullRequests; len(held) != 0 {
				t.Fatalf("after the end of the hold the stored wait of %s holds the pull requests %+v, want none", waitRoot, held)
			}
			rows := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseRead))
			if len(rows) != 1 || !rows[0].nextAt.Equal(ended) {
				t.Fatalf("after the end of the hold at %s the reads of %s's checks queued are %+v, want one due at %s: the read made while %s held the close opened no check",
					ended, waitRoot, rows, ended, linkedPR)
			}
			payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: rows[0].id, Kind: record.OutboxKindCloseRead, Issue: waitRoot, Payload: rows[0].payload})
			if err != nil {
				t.Fatalf("decode the read row %d of %s: %v", rows[0].id, waitRoot, err)
			}
			if read := payload.(record.CloseRead); read.Generation != waitGeneration {
				t.Fatalf("the read queued at the end of the hold is %+v, want one of generation %d", read, waitGeneration)
			}

			rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			check := productionCheck(t, rig.pool, waitRoot)
			if check == nil || !check.Open() || check.Repo != waitRepo || check.Number != waitRootNumber || check.MergeSHA != waitRootMerge ||
				check.Generation != waitGeneration {
				t.Fatalf("after the read the end of the hold queued, the production check of %s = %+v, want the open check of #%d at %s, generation %d",
					waitRoot, check, waitRootNumber, waitRootMerge, waitGeneration)
			}
		})
	}
}

// A final linked close waits silently when boot is the only remaining hold. The stored wait
// stays at its last complete terms, so an older publisher cannot upload an empty non-closed wait.
// Real check terms still publish and preserve the notice path, and boot resumes the close.
func TestAFinalLinkedCloseWaitsForBootWithoutPublishingAnEmptyWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		boot         bool
		queued       bool
		pendingCheck bool
		withdraw     bool
	}{
		{name: "no boot with a queued publisher", queued: true},
		{name: "no boot without a queued publisher"},
		{name: "boot only with a queued publisher", boot: true, queued: true},
		{name: "boot only without a queued publisher", boot: true},
		{name: "boot and an unresolved check", boot: true, queued: true, pendingCheck: true},
		{name: "a withdrawal leaves only boot", boot: true, queued: true, withdraw: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			owedMerger(t, rig)
			rig.mergeRoot()
			rig.stands(waitRoot, phase.Verifying, "testing")
			rig.fact(linksOf(waitRoot, 2, "testing", deployLink))
			rig.fact(linkRead(waitRoot, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "legion/"+waitRoot))
			var defect int64
			if tc.withdraw {
				defect = rig.seedDefect(waitRoot, "The page is blank after a save.")
			}
			check := passing("c-after", waitRootMerge)
			if tc.pendingCheck {
				check = noResult("c-after", waitRootMerge)
			}
			rig.read(waitRoot, answerOf(waitRoot, nil, check))
			rig.stands(waitRoot, phase.Verifying, "testing")
			pending := record.WaitWithdrawal{ID: 7, Text: "A saved page is blank.", Reason: "The merge fixed it.", At: rig.now}
			rig.withdrew(waitRoot, pending)
			before := rig.stored(waitRoot)
			if len(before.PullRequests) != 1 || before.PullRequests[0].Repo != deployLink.Repo || before.PullRequests[0].Number != deployLink.Number {
				t.Fatalf("premise: the stored wait holds %+v, want %s alone", before.PullRequests, linkedPR)
			}
			rows := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish))
			if len(rows) != 1 {
				t.Fatalf("premise: the queued publications = %+v, want one", rows)
			}
			backoff := rig.now.Add(2 * time.Minute)
			if tc.queued {
				rig.dueAt(rows[0].id, backoff)
			} else {
				rig.ranOut(waitRoot, string(record.OutboxKindCloseWaitPublish))
			}
			if tc.boot {
				rig.engine.AwaitBoot("api", "close-wait-boot")
			}

			rig.fact(deployClosed)
			rig.stands(waitRoot, phase.Verifying, "testing")
			undecided(t, rig.pool, waitRoot, "the final linked close")
			readBranches(t, rig.pool, rig.apply, waitRoot)
			if check := productionCheck(t, rig.pool, waitRoot); check != nil {
				t.Fatalf("after the branch read the production check = %+v, want none for a project without a production check", check)
			}
			wantNotices := 0
			if tc.pendingCheck || tc.withdraw {
				wantNotices = 1
			}
			if notices := noticesOf(t, rig.pool, waitRoot, "pr-closed-unmerged"); len(notices) != wantNotices {
				t.Fatalf("after the branch read the unmerged notices = %+v, want %d", notices, wantNotices)
			}
			if tc.boot {
				rig.stands(waitRoot, phase.Verifying, "testing")
				if writes := rig.statusWrites(waitRoot, "done"); writes != 0 {
					t.Fatalf("while boot is pending the done writes = %d, want none", writes)
				}
				if !tc.pendingCheck && !tc.withdraw {
					if stored := rig.stored(waitRoot); !reflect.DeepEqual(stored, before) {
						t.Fatalf("while boot alone holds the close the stored wait = %+v, want the previous wait %+v, also for the queued publisher", stored, before)
					}
					wantRows := 0
					if tc.queued {
						wantRows = 1
					}
					if after := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish)); len(after) != wantRows ||
						(tc.queued && (after[0].id != rows[0].id || !after[0].nextAt.Equal(backoff))) {
						t.Fatalf("while boot alone holds the close the publications = %+v, want the previous %d rows", after, wantRows)
					}
				} else {
					stored := rig.stored(waitRoot)
					if len(stored.PullRequests) != 0 || (tc.pendingCheck && len(stored.Checks) != 1) || (tc.withdraw && len(stored.Defects) != 1) {
						t.Fatalf("after the final linked close the stored wait = %+v, want only the remaining check or defect terms", stored)
					}
					if after := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish)); len(after) != 1 ||
						after[0].id != rows[0].id || after[0].nextAt.After(rig.now) {
						t.Fatalf("after the remaining terms changed the publications = %+v, want the queued row due now", after)
					}
					if tc.withdraw {
						publications := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish))
						rig.withdraw(waitRoot, defect, "The report duplicates the merged fix.")
						after := rig.stored(waitRoot)
						if len(after.Withdrawn) != 2 || after.Withdrawn[0] != pending || after.Withdrawn[1].ID != defect ||
							after.Withdrawn[1].Reason != "The report duplicates the merged fix." {
							t.Fatalf("while boot alone holds the close the withdrawals = %+v, want the pending and new withdrawals", after.Withdrawn)
						}
						stored.Withdrawn = after.Withdrawn
						if !reflect.DeepEqual(after, stored) {
							t.Fatalf("the boot-only withdrawal changed the stored terms: got %+v, want %+v", after, stored)
						}
						rig.stands(waitRoot, phase.Verifying, "testing")
						if after := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish)); !reflect.DeepEqual(after, publications) {
							t.Fatalf("the boot-only withdrawal changed the queued publications: got %+v, want %+v", after, publications)
						}
					}
				}
				rig.apply("close-wait-boot", intake.DaemonBooted{Boot: 1})
				if tc.pendingCheck {
					rig.stands(waitRoot, phase.Verifying, "testing")
					rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
				}
			}
			rig.stands(waitRoot, phase.Done, "done")
			if check := productionCheck(t, rig.pool, waitRoot); check != nil {
				t.Fatalf("after completion the production check = %+v, want none for a project without a production check", check)
			}
			if notices := noticesOf(t, rig.pool, waitRoot, "pr-closed-unmerged"); len(notices) != wantNotices {
				t.Fatalf("after completion the unmerged notices = %+v, want the same %d as before boot", notices, wantNotices)
			}
			stored := rig.stored(waitRoot)
			wantWithdrawals := 1
			if tc.withdraw {
				wantWithdrawals = 2
			}
			if stored.Closed == nil || len(stored.PullRequests) != 0 || len(stored.Checks) != 0 || len(stored.Defects) != 0 ||
				len(stored.Withdrawn) != wantWithdrawals || stored.Withdrawn[0] != pending || !stored.Entered.Equal(before.Entered) {
				t.Fatalf("after completion the stored wait = %+v, want a closed wait with its entry and %d pending withdrawals", stored, wantWithdrawals)
			}
			after := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish))
			if len(after) != 1 || (tc.queued && after[0].id != rows[0].id) || after[0].nextAt.After(rig.now) {
				t.Fatalf("after completion the publications = %+v, want one due now, reusing any queued publisher", after)
			}
		})
	}
}
