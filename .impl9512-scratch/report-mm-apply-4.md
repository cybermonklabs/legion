# Report: block mm-apply, fourth worker (MmApply4): in-place recovery test and three no-head controls — DONE

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write, no Bazel.
Scratch: `/legion/scratch/tmp/impl9512/mmapply4.Hvh2`. It holds `ctl.sh` (save/make/prove, as MmApply3's), the header
files `h-<name>.txt` and the logs `prove-<name>.log`. I proved each control in a `cp -a` copy of packages/envoy
(`repo/`, run with `GOWORK=off`), so no control was ever applied to the shared tree. I deleted the copy at the end; to
prove again, `cp -a` packages/envoy into `repo/packages/` and run `ctl.sh prove`.
Workspace run logs: `/legion/scratch/tmp/impl9512/mmapply4-run2.log` (the new test, -count=3) and `mmapply4-run3.log`
(TestANoHeadRefusalNeedsTheLeadersListing with no control).

## Files
- `packages/envoy/internal/fanout/scan/marks_recovery_live_test.go` (new, natslive):
  TestAnInPlaceRecoveryKeepsTheMarkedSessions, with helpers `recoveringOwner` (activates partition 0 through a proxy
  on a connection that reconnects, as predecessor_live_test.go's mailboxOwner does, with pass and fence refresh an
  hour away) and `turnUntil` (takes Turns until a read holds).
  It reuses `copyMailboxThrough` (predecessor_live_test.go), `wakeLog` (marks_handled_live_test.go), `messageTime`
  (marks_presence_live_test.go) and `retirementsOf` (marks_absence_live_test.go, another worker's file that is still
  changing: if that helper is renamed, this file stops compiling).
- New controls in `packages/envoy/internal/fanout/controls/`: `mm-apply-presence-lost-on-recovery.patch`,
  `mm-apply-presence-tail-not-rearmed.patch`, `mm-vmail-view-lost-on-recovery.patch`,
  `mm-vowner-refuse-own-view.patch`, `mm-vowner-refuse-leaderless.patch`, `mm-vowner-answer-unread.patch`.
- No BUILD file was touched: the new Go test file needs your Gazelle run.
- No code change was asked of MmApply2.

## The test
TestAnInPlaceRecoveryKeepsTheMarkedSessions, in one world with one recovery. envoy_presence's age is 240 h, which is
past three absence bounds.
1. Four sessions get registered contexts: `lapsing` and `absent` are marked (both answered applied), `pending` gets a
   PendingWrittenBack view through `SetMarkView`, and `unmarked` stays unmarked. A direct mail to `unmarked` is stored
   after both marks, so the restored mailbox stream's newest copy is past them.
2. `lapsing`'s presence put is read, and one check of absence reads the tail. The test waits until the committed
   checkpoint's presence position reaches the put.
3. ENVOY_MAILBOXES is snapshotted. The proxy is cut, the stream is restored under a new identity and `RequireRenewal`
   is checked, then the proxy is restored. Then `RecoverAfterHold` runs (began), `RebuildStep` runs to its end, and the
   test checks that the term is unchanged.
4. Mail is stored for `lapsing`. Checks of absence then run at from+0 h, +24 h, … +216 h and +217 h. Expected: no lapse
   of `lapsing`; `unmarked`'s context gets a retirement request; no marked session's context gets one; `pending` still
   reads PendingWrittenBack.
5. Expected: a check at the put's stored time + age − 1 min decides no lapse. A check at + age + 1 s decides exactly one
   WakeLapse, carrying the put's revision, seen through `MarksHooks.MarkWakeDecided`. A check at that time + RewakeInterval
   − 1 min decides no further wake of `lapsing`.

Run in the workspace (no `// Control ` line in internal/fanout outside controls/):
`go -C packages/envoy test -tags natslive -parallel 1 -count=3 -timeout 300s -v -run '^TestAnInPlaceRecoveryKeepsTheMarkedSessions$' ./internal/fanout/scan/`
```
--- PASS: TestAnInPlaceRecoveryKeepsTheMarkedSessions (7.87s)
--- PASS: TestAnInPlaceRecoveryKeepsTheMarkedSessions (7.73s)
--- PASS: TestAnInPlaceRecoveryKeepsTheMarkedSessions (7.18s)
ok  	github.com/sjawhar/envoy/internal/fanout/scan	22.842s
```
Measured time: at most 7.87 s per run, under the 25 s limit. The code was already in the tree, so the test was written
after its code; each named control below shows it failing.

## Controls
Each control: `git apply --check` on the workspace, then applied in the copy, its test run there by its header's
command and seen failing, then `git apply -R`.

| Control | Test | Failing line |
| --- | --- | --- |
| mm-apply-presence-lost-on-recovery (`recoverInPlace` without `CarryPresenceFrom`) | TestAnInPlaceRecoveryKeepsTheMarkedSessions | `marks_recovery_live_test.go:180: the owner decided the lapses [{Owner:theorem-session Lane:notifications.envoy.ownerwake.theorem-session OldestSeq:22 OldestAt:2026-12-24 22:02:55.699649921 +0000 UTC PresenceRev:0 WakeKind:lapse}] of ses_recovered_lapse_0 while its presence put, read before the recovery, still stood` (8.65 s) |
| mm-apply-presence-tail-not-rearmed (store/readers.go `PresenceReader` latch: `PresenceTailRead` on the first checked core alone) | TestAnInPlaceRecoveryKeepsTheMarkedSessions | `marks_recovery_live_test.go:183: past three absence bounds after the recovery the owner requested no retirement of the unmarked ses_recovered_unmarked_0's context` (7.69 s; the new core's clocks never count, so no lapse comes either) |
| mm-vmail-view-lost-on-recovery (`restoreViews` sets no view on the new core, keeps `MarksLoaded`) | TestAnInPlaceRecoveryKeepsTheMarkedSessions | `marks_recovery_live_test.go:192: past three absence bounds after the recovery the owner requested the retirements map[ses_recovered_absent_0:map[c1eb…999f:[8]] ses_recovered_lapse_0:map[0d86…cada:[4]] ses_recovered_pending_0:map[3c7f…b86a:[12]]] of marked sessions' contexts, by session and context, want none` (7.17 s) |
| mm-vowner-refuse-own-view, (3) (`readHeads` answers NoLiveHeadConfirmed from the view alone, no listing) | TestANoHeadRefusalNeedsTheLeadersListing, row 1 | `marks_heads_live_test.go:80: while the leader's listing of the session's head keys does not answer: fan-out answered the mark b37a4fd248976b880943f11058f8582e of ses_no_head_0 with {… Applied:<nil> Refused:0x325c0595eb50 …}, want no answer` (10.68 s) |
| mm-vowner-refuse-leaderless, (3b) (a listing refused as answered by a member that names no leader confirms no live head) | TestANoHeadRefusalNeedsTheLeadersListing, row 2, leaderless step | `marks_heads_live_test.go:94: while a member that knows no leader answers the listing of a head the view lacks: fan-out answered the mark b24da519d6d7d2b41269ab567764a845 of ses_lacked_0 with {… Applied:<nil> Refused:0x23ada3d35090 …}, want no answer` (8.17 s) |
| mm-vowner-answer-unread, (3b) (a listing that reaches no responder is taken as listing no head, so the mark is answered) | TestANoHeadRefusalNeedsTheLeadersListing, row 2, no-responder step | `marks_heads_live_test.go:101: while the listing of a head the view lacks reaches no responder: fan-out answered the mark f29c3d9ff3f3f3aefbc421c2a7d7599b of ses_lacked_0 with {… Applied:<nil> Refused:0x3bd5663b37f0 …}, want no answer` (12.23 s) |

TestANoHeadRefusalNeedsTheLeadersListing with no control, in the workspace:
`--- PASS: TestANoHeadRefusalNeedsTheLeadersListing (22.18s)`, `ok … scan 22.204s`.

## Checks at the end (workspace)
- `go -C packages/envoy vet -tags natslive ./internal/fanout/...`: no output, exit 0.
- `gofmt -l packages/envoy/internal/fanout/scan/marks_recovery_live_test.go`: no output.
- `git apply --check` on the shared tree passes for all six new patches. None is applied, and no `// Control ` line
  exists in internal/fanout outside controls/.

## Departures and readings
1. Both clauses of the test run on one recovery, absence first, then the lapse. envoy_presence's age is 240 h, so the
   three bounds (217 h of checks) pass before the carried put expires. The block lists the two clauses in the other
   order, as separate parts of one test.
2. The test drives the owner by hand, as predecessor_live_test.go does, and passes each check's `now` to
   `CheckAbsence`. That is the value Run would pass from a fake clock. The owner's own clock stays real, so its
   liveness renewals go on through the writer hold. The brief suggested a fake clock.
3. Added beyond the block: an unmarked session whose context must retire past the bound after the recovery. This
   shows the absence checks do count, so "no marked context retires" cannot pass vacuously. Its mail, stored after the
   marks, also keeps the rebuild from deciding the marks again. In my first draft (no such copy), the rebuild re-decided
   the marks at 9 and 10 (log: "a mark waits under a hold of the mark state"). A replay that applies would set the views
   again through the hand-off and hide part of mm-vmail-view-lost-on-recovery.
4. "A pending view stays pending" is checked in two places. One is `MarkPending`, which reads the marks loop's views;
   the recovery does not touch those. The other is the core: the pending session's context owes no retirement. Under
   mm-vmail-view-lost-on-recovery, the core check fails.
5. mm-vmail-view-lost-on-recovery drops only the `SetMarked` loop of `restoreViews` and keeps `MarksLoaded`. Dropping
   the whole call would leave the new core's marks unloaded, so it would owe no absence at all, and only the lapse
   clause would see the loss.
6. mm-vowner-answer-unread reads (3b)'s "heads read that did not answer" as the no-responder answer. A control that
   answers on every unanswered listing would first fail row 1's refused listing (:80), the same line as
   mm-vowner-refuse-own-view.
7. mm-vowner-refuse-leaderless matches the error text "names no leader" (bus `answeredByLeader`), and
   mm-vowner-answer-unread matches "no responders" (`nats.ErrNoResponders`). Each patch stays one hunk, with no import
   change.
8. These patches edit marks_loop.go, marks_owner.go, partition.go and store/readers.go. MmApply2 is still editing
   some of those files (marks_loop.go's lines moved by 4 while I worked). A later edit near a hunk needs that patch
   re-cut.
9. Observation: TestANoHeadRefusalNeedsTheLeadersListing (MmApply2's test) took 22.18 s in my workspace run, near the
   25 s limit; report-2 has 17.17 s.

## Not done
Nothing in scope is left. CI was not read: the assignment did not ask for it.
