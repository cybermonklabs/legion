# The properties of way A's model that the search breaks on snapshot 4

Snapshot 4's rules had two real faults, both about the missing-row gap, and each let fan-out copy a message twice (section 6). Snapshot 5 repairs both, and my search confirms that.
In `way-a-moves` the model leaves out two rules that the design has: a replaced list stays for 72 hours, and a row's list of an earlier log counts only up to the restored end. The other broken properties are worded wider than the design.
The architect has answered both questions. Seven changes go to the model's owner.

Snapshot 4 is `way_a.qnt` with sha256 `6c88ea61d0bd4dcdba5439a7c5e894f1118622bdf947a63d8f7481fabb572655`.
I replayed each violation on it at 40 steps with the seed that found it, and then searched for shorter traces of the same models.
The four properties that Main named are `NumberNeverLowered`, `MovedNoUnaskedCopy` and `BothOnlyOpen` in two models. The shorter searches broke four more, and those are here too.
No rule of the model is changed. Each test below ran on a copy outside the repository.

The cases are: (a) a bound or initial state of ours that the module does not allow; (b) a property worded wider than the design; (c) a fault of the design. I needed one more: (d) the model leaves out something that the design does.

| Model | Property | Cause in one line | Case |
|---|---|---|---|
| `way-a-loss` | `NumberNeverLowered` | Fan-out's bucket loses its own last write, under the same identity | b |
| `way-a-loss` | `AtLeastOnceL` | The log or the bucket loses confirmed writes, under the same identity | b |
| `way-a-moves` | `MovedNoUnaskedCopy` | The model drops a replaced list at once | d |
| `way-a-moves` | `MovedNoSilentLoss`, `MovedStandingCopied` | The same; and a restore that removes the move's first list | d; the restore is b, with question 1 |
| `way-a-open-both` | `BothOnlyOpen`, `ConfirmedShown` | A page is under way when the replaced session signs in | b, with question 2 |
| `way-a-renewals` | `BothOnlyOpen` | The same | b |

The traces are in `/legion/scratch/tmp/waya/p5/violations/`, and each file name below is in that directory.
`python3 -I /legion/scratch/tmp/waya/p5/show-trace.py <file>` prints one step by step.

## 1. `way-a-moves`: the model drops a replaced list at once

**Case d.** When a session writes a new list, `wayAMoves` treats the one before it as gone. The slice passes it as if it were no list, and a new owner reads only the newest one.
The design keeps it:

- INFRA-7053's text, line 282 of `/legion/scratch/tmp/waya/7053-spec.md`: "An older list stays beside a newer one for its 72 hours, so a slice that is up to 66 hours behind still finds the one that counted at its place."
- Line 310, for a new owner: "Only the oldest of these entries counts", of those above the slice's place.

Neither trace below has a loss or a restore.

**A lost message that nobody is told of** (`MovedNoSilentLoss`, and with it `MovedStandingCopied`), `moves-silent-no-loss.itf.json`, 24 steps:

1. The session moves. Its first list, {A}, stands at number 2, and fan-out takes the move's start with it.
2. The session follows B: the list {A, B} stands at number 3. Two messages of topic B come at 4 and 5.
3. The program sends the same list once more, at number 6.
4. Fan-out reaches number 3 only now. In the model that list is gone, so fan-out still copies by {A}.
5. It passes the message at 4 with no copy and no gap.

**An older message that nobody asked for** (`MovedNoUnaskedCopy`), `moves-unasked-no-loss.itf.json`, 18 steps:

1. Fan-out's owner stops. A message of topic B comes at number 1, and the session moves.
2. Its first list, {A}, stands at number 2 and starts from 0. Then it follows B: the list {A, B} stands at number 5, also with `from` 0.
3. A new owner starts. In the model it finds only the list at 5, takes the move's start with it, and copies the message at 1.

**Mail from before the follow, by a second take of the start** (`NoEarlyFollowMail`), `form-all-rest.itf.json`, 24 steps, with a lost bucket and a restore.
The owner stops between the mark and the row's note, and the session follows B in between. A new owner finds only the newer list and takes the move's start with it.
Line 230 of `cur/design-md.txt` rules this out: "A new follow between mark and note never applies to older marked mail".

**The test.** I let the slice read a list that a newer one has replaced, for its 72 hours, and let a new owner take the list that is in force at its place.

| Search, 40 steps | Unchanged model | With the replaced lists kept |
|---|---|---|
| No loss, no restore | breaks all three | all five properties of the module hold, 60,000 samples |
| Fan-out's bucket lost once, no restore | breaks `MovedNoUnaskedCopy` | all five hold, 40,000 samples |
| One restore, no lost bucket | breaks all three | breaks `MovedStandingCopied` and `MovedNoSilentLoss`, see section 2 |

Main's trace, `way-a-moves-seed.itf.json` (37 steps), has a lost bucket. The design accepts what it shows: "The move starts again and skips extant copies, but a later topic can bring pre-follow mail" (line 232 of `cur/design-md.txt`), and the same in line 22 of `cur/spec.txt`.
With the replaced lists kept, the search no longer finds that effect. So the design's sentence may allow more than fan-out will do.

## 2. `way-a-moves`: a restore that removes the move's first list

**Case b, with a question.** `moves-short.itf.json`, 20 steps:

1. The session moves. The read service writes the record: "the move's first list does not stand yet". A backup is taken here.
2. The first list, {A}, goes out with `from` 0, and fan-out notes that it has taken this start.
3. A message of topic B comes. The session does not follow B.
4. The log and the records come back from the backup. The first list is gone, and the record says again that none stands.
5. The session now follows A and B. By the record this is the first list, so it goes out as {A, B} with `from` 0.
6. Fan-out's row still says that the start is taken, so the message of B is not copied.

The properties now call that message owed, because the only list in the log names B and counts from 0.
The agent followed B only after the message.
Line 230 of `cur/design-md.txt` supports both readings: "The move's first list counts from the capped `from`; a later follow counts only from its own position", and "Only the row's move note says fan-out took `from`".

**Question 1 to the design's owner:** after a restore that removes the move's first list, does a topic that the agent has added since count from the move's `from`, or from the new list's own place?
I recommend the new list's own place. The agent had not followed B when the message came, and fan-out then needs no new rule.
**The architect's answer:** a topic added since counts from the new list's own place. After a loss of fan-out's bucket, mail from before the follow may come, and the property may not forbid that.

**The search with that reading**, 40 steps, with the replaced lists kept, and with a topic of a later list counted from the first list in the log that names it:

| Search | Result |
|---|---|
| One restore, no lost bucket | `MovedNoUnaskedCopy` breaks (`k2-restore-since.itf.json`, 35 steps). The two changed properties had not broken by then. |
| One restore, no lost bucket, only the two changed properties required | `MovedStandingCopied` and `MovedNoSilentLoss` break (`k2-since-only2`, 27 steps, and `k2-since-only`, 34 steps, in `/legion/scratch/tmp/p5work/k2/`). Both are the second trace below: the lost bucket is not needed. |
| One restore and one lost bucket | `MovedStandingCopied` and `MovedNoSilentLoss` break (`k2-all-since.itf.json`, 37 steps). |

**Case d for each of these breaks: the model compares list numbers of two logs.** After the restore, fan-out's row still names a list by its number in the old log. The model takes that number as a place in the new log:

- In the first trace the row names {A, B} at 4, and the restored log ends at 1. The session has dropped B, but its new list is not written yet. A new message of B comes at 2, below 4, so fan-out copies it.
- In the second trace the row names {A} at 2, and the restored log is empty. The new list {A, B} stands at 1, below 2, so fan-out reads past it and does not copy the message of B at 2.

The design forbids both. Line 171 of `cur/design-md.txt` lets a list of the earlier log count only "with its own number at or below `envoy_recovery.through`", and line 210 says "never by plain number".
**Decided:** fan-out's note that it took a move's start counts only while that list's own number is at or below the restored end. Else the note is void, and fan-out begins again at `from`, or at the restored end if that is lower.
An 18-step script shows the break, and with this rule the message is copied (`hypotheses6/t_k2.qnt`, `t_k5.qnt`).
A void note must also void the row's `stay`: else `passed` counts mail as handled before fan-out has begun again (`k5-short.itf.json`, 20 steps).
With the note kept, mail of A that survived the restore is lost (`k6-short.itf.json`, 20 steps).

I tried that rule on a copy (`hm_k4.qnt`), but my copy leaves the mark without a list after the restore, so its breaks say nothing. The rule needs the architect's hand.

**The extra check: A's mail between the restored end of the log and the new list.** The search reaches the case and shows mail of topic A there that is neither copied nor told (`k2-between.itf.json`, 24 steps).

- **It is not copied.** The architect says that the row's list {A} covers this mail. By line 171 it does so only if that list's number is at or below the restored end, and then the list is also still in the log. If the restore took the list away, nothing in the log asks for this mail until the new list comes.
- **It is told, by the parent, and the model leaves that out.** Point 8, line 335 of `7053-spec.md`: after a new log identity "there is a gap", and "the gap reaches up to that list and stays in the record until the host has shown it". `wayAMoves` has no such gap, and its `owed` passes over this mail, so none of its properties sees the case.

So no message is lost in silence by the design. The model can show that only with the read service's gap in it.
In a second trace (`k3-between.itf.json`, 25 steps) the owner reads the move's start before the restore and writes it after. The start's number 1 of the old log then hides message 1 of the new log. In module `wayA` a restore ends every connection, so its owners start again. `wayAMoves` should do the same.

## 3. `way-a-open-both` and `way-a-renewals`: a page under way

Traces: `way-a-open-both-seed.itf.json` (15 steps), `open-both-short.itf.json` (17), `way-a-renewals-seed.itf.json` (21), `renewals-short.itf.json` (12) and, for `ConfirmedShown`, `both-shown.itf.json` (18). All show one cause:

1. Session A was replaced, and its successor reads A's mailbox.
2. The read service judges a page for the successor and finds that it may read it.
3. A's program comes back and signs in. From here on A reads its own mailbox.
4. The page from step 2 reaches the successor's library, and its host acts on the message.
5. A acts on the same message too, without the line that another session has handled it.

Both properties allow this only for a copy that the successor held in its library or open in its host when A signed in. A page under way counts as neither.

**Case b.** Line 344 of `/legion/scratch/tmp/waya/7053-spec.md` allows it: "Its library hears of it with the answer to its next receipt, or at the latest with its next heartbeat", and "a copy counts as open until its receipt is answered, so at most 16 messages can reach both without a word".

**The test**, 20,000 samples of 40 steps for each model: all four properties hold if a page under way counts as held. They also hold if the judging and the arrival of a page are one step.

**Question 2 to the design's owner, small:** what does the successor's library do with a page that arrives after it has heard of the change?
Line 344 says only that it drops what it has not given to the host by then.
I recommend that it drops such a page too, which keeps the number at 16.
**The architect's answer:** the library drops such a page, and the 16 stay.

## 4. `way-a-loss`: confirmed writes lost under the same identity

**Case b for both properties.** Each trace starts with a confirmed write that is lost while its store keeps its identity. The module and the design rule that out:

- `way_a_loss.qnt`, header: "every hub server runs with `sync_interval: always`, so the model takes the premise that a confirmed write is lost only together with a new identity of the store". It calls the module "premise fails" and says "It is not extended".
- Line 462 of `/legion/scratch/tmp/waya/7053-spec.md`: "If a store has lost confirmed writes and no server says so, delivery stops there and an operator acts", and "nothing repairs itself".

**`NumberNeverLowered`**, `way-a-loss-seed.itf.json` (23 steps) and `loss-LossTwice-short.itf.json` (8 steps). In the short one:

1. The owner stores the copy for s1 at mailbox number 1.
2. The mailbox stream loses that copy. The copy for s2 then takes number 1.
3. The owner writes its batch: both rows name number 1.
4. Fan-out's bucket loses that batch, and both rows name 0 again.
5. The owner starts again and finds only the copy of s2. Its next batch writes 0 for s1, under the same loss value.

The property's record of the highest number still counts the write that the bucket lost in step 4. The owner lowered nothing that it could read.
The architect of INFRA-8633 wrote earlier that "a number is never lowered under one pair" is no guarantee where two stores lose writes together ([comment](dispatch://INFRA-7053/comment/4c8b08af-0454-46d2-95b5-58036faab1f0)). The decision there was the hub's setting, and no further check.

**`AtLeastOnceL`** breaks in four orders:

| Trace | Order |
|---|---|
| `loss-LogLoss-short.itf.json` (8 steps) | The owner reads entry 1. The log loses it, and a new message takes number 1. The owner writes its place as 1, so the new message is never copied. |
| `loss-LateTakeover-short.itf.json` (7 steps) | The same, from the other starting state. |
| `loss-round-late-repaired.itf.json` (29 steps) | The owner copies message 1 for s2 and stops. The log loses the entry, and a new message takes number 1. The new owner takes s2's old copy for a copy of the new message. |
| `loss-guard.itf.json` (34 steps) | The mailboxes lose copies, and the owner declares that and marks both sessions. Then the bucket loses its last writes, and the marks with them. |

The architect knows the first order. The model holds it as the run `lossInsideRoundFindingTest`, which expects the property to break.
The third order breaks also with the considered repair `leader-since-check` on, since the loss falls between two rounds.

**What holds:** the profile `mboxLoss`, 100,000 samples of 40 steps, and the profile `caughtUp`, the same number. The profiles `lossTwice`, `logLoss` and `lateTakeover` break.

## 5. One more, outside the registered searches

In the profile `pmD` of `wayAOpenBoth`, the property `VP2` breaks (`variant-pmD.itf.json`, 14 steps).
Session C holds the names of A and B when B signs in again, and the read service stops before it closes its open look.
`VP2` leaves such a look out of account. `VP2R`, the later wording that the model takes from INFRA-7180's decision, speaks only of states with no look open, so this trace does not break it.
The catalogue searches the profile `pm`, where `VP1`, `VP2` and `VP3` hold, and not `pmD`.

## 6. The core's form: breaks that the registered searches did not show

These came up as controls: I search each planted fault beside the unchanged form. Snapshot 4, at most 60 steps:

| Profile | Property | Trace | Cause | On snapshot 5 |
|---|---|---|---|---|
| `tiny` | `NoRepeat` | `one-tiny-repeat-28.itf.json` (27 steps) | 1 | holds |
| `tiny` | `GapOnce` | `two-tiny-once.itf.json` (45) | 1 | holds |
| `tiny`, with cause 1 repaired on a copy | `NoRepeat` | `fix-tiny.itf.json` (53) | 2 | holds |
| `tinyLost` | `NoRepeat` | `one-tinylost.itf.json` (42) | 1 | holds |
| `tinyLoss` | `GapEntryFirst` | `one-tinyloss-first-30.itf.json` (30) | 3 | breaks |
| `logRestore` | `NoRepeat` | | 4 | breaks |
| `cutCases` | `AtLeastOnce` | `one-cut.itf.json` (50) | not studied | breaks |
| `tinyRow` | `NumberCurrent` | | 5 | breaks |

"Holds" means all sixteen properties of `wayAChecks`, 6,000 samples for each of two seeds, with one session and with two.
`tinyRow` was searched on snapshot 5 only.

1. **Case c, repaired in snapshot 5.** A former owner's copy lands after the new owner's tail read. The new owner owes the missing-row gap, writes it over that copy, and skips the comparison with the mailbox. Its mark stays below the message, so it copies the message again. Snapshot 5 raises the mark with the gap. Its planted fault `row-lost-keeps-mark` takes the repair out again, and the search in `tiny` finds the repeat (run 323).
2. **Case c, repaired in snapshot 5.** A former owner that still runs gets its row write refused, then owes the missing-row gap and writes it. Snapshot 5 lets only a new owner write that gap.
3. **Case b.** The log loses its start. The read service tells the session at its next sign-in of everything up to number 3, and fan-out passes message 3 with no gap entry. The session was told before the later copy came, but the property counts only fan-out's entries. It should count the service's gap too.
4. **Case b.** I read only the actions of this trace: the second copy is stored after the restore. The parent allows it at line 443: "Some copies are stored twice, and the host's record hides the second."
5. **Case b.** The last step of the trace is the store's own: the row falls back to an earlier value. The property compares the row with the newest copy in that same state. `wayATinyRowTlc` asks for this property, so TLC will stop there too.

The snapshot's own comment says that no simulation picks `cutCases`, so I did not study its break.

## What has to change before these models can be required to hold

The searches keep their 40 steps. These changes belong to the architect's snapshot, and I have made none of them:

1. `way-a-moves`: let the slice and a new owner read a list that a newer one has replaced, for its 72 hours. The text that I tested is in `/legion/scratch/tmp/waya/p5/hypotheses/hm_k2.qnt`, lines 225 and 282 to 284.
2. `MovedStandingCopied` and `MovedNoSilentLoss`: follow the answer to question 1.
   Let `MovedNoUnaskedCopy` allow mail from before the follow after a lost bucket.
3. `BothOnlyOpen` and `ConfirmedShown`: count a page under way as held.
4. `way-a-loss`: start the search only from `mboxLoss` and `caughtUp`, and keep the other three profiles as scripted findings, since the premise rules them out.
5. `way-a-moves`: after a restore, end the owner's work, let the row's list count only up to the restored end, and add the read service's gap up to the new list.
6. `GapEntryFirst`: count the read service's gap. `NumberCurrent`: leave out a row that the store took back.
7. The nine scripted runs below.

## A script that shows `no-log-id` again

`numberWithoutLogTest` no longer reaches its fault, because the missing-row gap comes between the late copy and the new owner's write.
This order avoids the gap: r1 writes the session's row before it copies, and r2 writes the row before the late copy lands.
On snapshot 4 it breaks `AtLeastOnce` on the fault's copy. The property holds with the same steps on the form. Both results are the same on `7db97391`:

```quint
initProfile("logRestore").then(publish("B")).then(publish("B"))
  .then(handle("r1", "s1", false)).then(writeRow("r1", "s1")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
  .then(pushAny).then(storeAny).then(handle("r1", "s1", false)).then(pushAny).then(pause("r1"))
  .then(takeover("r2")).then(writeRow("r2", "s1")).then(storeAny)
  .then(logRestore(2)).then(reconnect("r2")).then(readIds("r2")).then(publish("B"))
  .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
  .then(pushAny).then(storeAny).then(check("r2", "s1"))
  .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
  .then(pushAny).then(storeAny).then(wk("r2")).expect(not(AtLeastOnce))
```

## Nine scripted runs that fail on the unchanged snapshot

- `way_a_gap`: `gapTakeoverCaseTest`, `gapStopCaseTest`, `gapStopAfterRowCaseSingle`, `gapServedCaseTest`
- `way_a_writes`: `mRestoreCaseSingle`, `noAnswerRestoreCaseSingle`, `endedSessionCaseSingle`
- `way_a_row_loss`: `judgedAfterBCaseRow`
- `way_a_takeover`: `numberWithoutLogTest`, a fault run that no longer reaches its fault

Seven of them stop at a `handle` of the new owner that is not enabled. `endedSessionCaseSingle` stops at its last `finish("r1")`, and `judgedAfterBCaseRow` reaches its end with another result than it expects.
The architect's reading of the first seven, not confirmed by a run: the new owner rule makes the session wait for `missingRowGap`, and these scripts never call it (`/legion/scratch/tmp/wa-repairs/PROGRESS.md`, 05:54Z).
The architect is already writing snapshot 5 (same file, from 06:47Z). I have not checked which of the points above it covers.
