# Part C: run-or-carry list for the frozen candidate

- Candidate: `39aaf09edf24c70b459cd449c282aaedef511149`. The head of #16358 is now `3931362c75ec1a920e0753cf3cc908b18d96cd5e`. Every row here counts for it too, as "The merge of main" and "The last head" below say. Before it stood `108a38117378d1d185d29d338757f704814352c5`, which differs only in `skills/envoy/SKILL.md` and two changelog entries, and holds no other change to code or tests. So every row here counts for it: the scripted model does not act on the skill's words. It differs from `fed742864339e58171a3646a99fc901474842cb4` only in the unit test file `host-records-stop-returns.test.ts`. This list was first made for `494bfce5`. `9dea2775` then changed three lines in `copiedFollows`, and `fed74286` changed about 20 lines in `extensions/envoy.ts`, as the last three rows of the next table say. No row's decision changes by either. It holds main `06f2ab4dcf8e55502d9f8d943893a9fb95f4332f`.
- Prior tested head: `b40986ef56c578e16e561fb891a7f379b04260d6`, on main `85babb4cd3fa44a0d047af4af58c1374dac9c974`.
- Driver: `f108a8cb0a26bcda5b8499f15825fedc5e9bf64d` for the rows still to run. The carried rows name their runs.
- Authority: spec v50, Verification v44, and the architect's bar in dispatch://INFRA-8612/comment/b8f0d1a0-5978-46ee-a6ec-9d403f6cffdf. The bar says: "your runs on `b40986ef` count for each row that these five don't touch. At the pushed head: the rows with a Stop or a Retry of a typed message, the fork, and one plain pass over the rest of the list's first rows."
- No whole check passes at this merge. A carry here is the carry of one row's result.
- If the pushed head is another commit, this list is made again from that diff.

## What the product diff changes

| Repair | Code | A row meets it when |
| --- | --- | --- |
| Repeat line | `mayRepeat()`, `handPersonTurn` | An earlier process handed over a card or side question of the message, that hand-over is still open, and a **later attempt** comes. The same attempt already had its line at `b40986ef`, since it comes back as a card. New are a later attempt in the other mode or with its own key, and the line on the person's typed words. Typed commands never get it. |
| Stop order | `mayHaveRun`, `turnWithdrawn` / `withdrawUnhanded(..., save)` | A Stop takes back a typed message that may be a repeat, or whose saved attempt was not read from Dispatch yet. The Stop is now saved before the person is told, which can add up to 1.5 s to its answer. |
| Lane | `relayed.release()` where acceptance ends without a value | A Stop ends a person's message while it is being accepted. Every other end freed the lane before this diff: `complete` resolves `admitted` itself, and so do `finishCommand` and `refuseOffWorker`. |
| Fork | `host-records.ts`, `printedCards` in `record-takeover.ts` | A journal holds another session's records or cards. |
| Stop that still counts (`fed74286`) | `finishStopWithdrawal` adds the attempt to `owner.stoppedAttempts` | A Stop took a message back, and the same attempt comes again to the same process. |
| Retry asked for again (`fed74286`) | `cameAsCard()` in place of the repeat mark | A Retry was noted, Dispatch did not accept it, a kill followed, and **another attempt** came as a card whose hand-over is still open. For an unchanged copy of the same attempt both tests answer the same, so a card that comes back stays a card. They also differ for the same attempt with corrected words under a new event, and for an ordinary card with the same key. No row drives either. |
| Lane, once more (`fed74286`) | `frame.release()` after `handFrame` | A Stop ends a message during a controller session's check of who sent it. On every other way the frame was released before, and a second release does nothing. |

`earlierHandOvers` keeps only identities that `decideDelivery` calls unseen. So a restart after every message was finished meets none of the first three. The fork repair applies at each read of a journal.

## Run

**All rows of this table pass at `39aaf09e`.** Plain: [52675175816](https://github.com/cybermonklabs/legion/actions/runs/52675175816). Fork: [52675120204](https://github.com/cybermonklabs/legion/actions/runs/52675120204). Held: [52675236269](https://github.com/cybermonklabs/legion/actions/runs/52675236269) on `b3f53cae`. Private: the SQL receipt run at `39aaf09e`. Details are in dispatch://INFRA-8612/artifact/tester-runs-md, "Part C at its pushed head 39aaf09e".

| Schedule | Stores | Decision | Build | Reason |
| --- | --- | --- | --- | --- |
| `stop/own-picture-returned-card` | file, sql | run | plain | Stop of a typed message; steer and aside, submitted and never submitted |
| `stop/own-picture-stop` | file, sql | run | plain | Stop of a typed message; steer and aside, submitted and never submitted |
| `lost-record/pi-fork-upgraded` | file, sql | run | fork | the fork; as a part of `pi-fork` it failed in both stores (52620850327). `pi-fork` runs this row and the next in one, so it is not run beside them |
| `lost-record/pi-fork-fresh` | file, sql | run | fork | the fork; the same |
| `handled/after-answer` | file, sql | run | plain | Retry of a typed message |
| `handled/later-attempts` | file, sql | run | plain | Retry of a typed message |
| `handled/retry-in-the-other-mode` | file, sql | run | plain | Retry of a typed message |
| `handled/retry-killed-at-the-row` | file, sql | run | plain | Retry of a typed message, and a typed message was still open when the first process was killed, so the second one reads the repeat mark, or ends it at acceptance |
| `handled/corrected-words` | file, sql | run | plain | Retry of a typed message |
| `handled/retry-with-its-own-key` | file, sql | run | plain | Retry of a typed message |
| `upgrade/legacy-takeover` | file, sql | run | plain | Retry of a typed message after the upgrade |
| `upgrade/over-an-older-build` | file | run | plain | Retry of a typed message after the upgrade |
| `upgrade/over-an-older-build-on-the-database` | sql | run | plain | Retry of a typed message after the upgrade |
| `upgrade/killed-at-the-take` | file, sql | run | plain | Retry of a typed message, and an open attempt taken over from the release |
| `upgrade/other-mode-after-the-upgrade` | file, sql | run | plain | Stop on the release and Retries after the upgrade |
| `stop/corrected-then-stopped` | sql | run | plain | Stop and a second attempt of a typed message. The row always opens the SQL store, so there is no file run of it |
| `stop/retried-then-stopped` | file, sql | run | plain | Stop and a second attempt of a typed message |
| `stop/behind-a-picture` | file, sql | run | plain | Stop of a typed message |
| `stop/stopped-while-asking` | file, sql | run | plain | Stop of a typed message |
| `stop/stop-not-known-retry` | file, sql | run | held | Stop, then a Retry after a restart |
| `stop/still-in-envoy` | file, sql | run | plain | Stop of a typed message |
| `receipt-time/requested-save` | sql | run | private | SQL: run once with the disk witness, on the private runner. File: carry (p99 15 ms), since the diff changes how a journal is read at a start and no save |
| `lost-record/pi-fork-written-by-main` | file, sql | run | fork | the bar's point 6: a card that today's release wrote in the fork, after the upgrade. No other row drives it. Its fixture is in the final driver `f108a8cb` |
| `expiry/reconnect-losses` | file, sql | run | plain | the b409 run used the listener of main `3395b1b2`, which did not hold #2404. That change rewrote the expiry walk that this row drives. On the candidate's own listener |
| `expiry/unread-losses` | file, sql | run | plain | the same |

"held" is the candidate with the observation patch `b40986ef..39c0f763`, which applies to the candidate without a conflict. "observer" is that build with one more line of evidence in `ended-subagent-mail.ts`. `repeat/killed-*-the-note` in files uses the corrected fixture `1be3a1ec...`. The driver of the runs is made by `compose-c-driver.sh` on `2e1c6ac6`; it adds that fixture, the child rows and the rows of the repairs.

## Carry

A carry keeps the result and the controls of its run. "plain pass" marks one of the eight rows that the bar's last clause adds: once, in the store that is named, with no control. The architect confirmed them in dispatch://INFRA-8612/comment/277089a2-97a1-4e6a-a9f5-7e3ed6a7457b, and put Start and Outage in the database.

| Schedule | Stores | Decision | Run | Why the diff does not reach it |
| --- | --- | --- | --- | --- |
| `rollback/new-old-new` | pods | carry | 52656975029 | session mail, and one `!` command of the older build, which the repeat line leaves out; no Stop, no Retry of a typed message, no fork |
| `handled/answer-behind-a-proxy` | pods | carry | 52656975029 | side questions and commands without a restart, Stop or Retry; acceptance ended before Dispatch went away |
| `upgrade/accepted-before-note` | file | carry | 52618213561 | only the same attempt comes back, and it had its line at b409 already; no Stop |
| `upgrade/accepted-before-note-on-the-database` | sql | carry | 52618213561 | only the same attempt comes back, and it had its line at b409 already; no Stop |
| `handled/message-kinds` | file, sql | carry | 52618628099 | only the same attempt comes back, and it had its line at b409 already; no Stop |
| `handled/shell-command` | file, sql | carry | 52618628099 | a started command goes to its recovery before acceptance, and no Stop meets it, so the new release of the lane changes nothing |
| `handled/answer-not-taken` | file, sql | carry | 52618628099 | a started command goes to its recovery before acceptance, and no Stop meets it, so the new release of the lane changes nothing |
| `handled/kill-at-the-row` | file, sql | carry | 52618213561 | the saved row is found before any hand-over |
| `handled/late-while-dispatch-is-away` | file, sql | carry | 52613586043 | only the same attempt comes back, and it had its line at b409 already; no Stop |
| `repeat/killed-after-the-note` | sql | carry | 52618213561 | only the same attempt comes back, and it had its line at b409 already; no Stop |
| `repeat/killed-before-the-note` | sql | carry | 52618213561 | only the same attempt comes back, and it had its line at b409 already; no Stop |
| `repeat/killed-while-a-picture-loads` | file, sql | carry | 52618213561 | only the same attempt comes back, and it had its line at b409 already; no Stop |
| `outage/killed-in-the-save` | sql | carry | 52618213561 | only the same attempt comes back, and it had its line at b409 already; no Stop |
| `handled/late-command-killed-after-refusal` | file, sql | carry | 52618628099 | a command that Dispatch refuses, so it goes on to a card; the repeat mark for the same attempt is as it was |
| `handled/late-command-killed-after-handover` | file, sql | carry | 52618628099 | a command that Dispatch refuses, so it goes on to a card; the repeat mark for the same attempt is as it was |
| `upgrade/accepted-command-before-note` | file | carry | 52618213561 | a typed command, which the repeat line leaves out; no Stop meets it, so the lane was free already |
| `upgrade/accepted-command-before-note-on-the-database` | sql | carry | 52618213561 | a typed command, which the repeat line leaves out; no Stop meets it, so the lane was free already |
| `upgrade/github-source-takeover-file` | file | carry | 52618213561 | no typed message of a person; the fork repair changes only journals that hold another session's records or cards |
| `upgrade/github-source-takeover-sql` | sql | carry | 52618213561 | no typed message of a person; the fork repair changes only journals that hold another session's records or cards |
| `upgrade/slack-source-takeover-file` | file | carry | 52618213561 | no typed message of a person; the fork repair changes only journals that hold another session's records or cards |
| `upgrade/slack-source-takeover-sql` | sql | carry | 52618213561 | no typed message of a person; the fork repair changes only journals that hold another session's records or cards |
| `upgrade/agent-person-key-second-takeover-file` | file | carry | 52632006778 | the same attempt comes back on the path of b409, and no Stop or Retry follows |
| `upgrade/agent-person-key-second-takeover-sql` | sql | carry | 52632006778 | the same attempt comes back on the path of b409, and no Stop or Retry follows |
| `handled/command-deadline-hung` | file, sql | carry | 52637565596 | a typed command, which the repeat line leaves out; no Stop meets it, so the lane was free already |
| `handled/command-deadline-slow-refusal` | file, sql | carry | 52637565596 | a typed command, which the repeat line leaves out; no Stop meets it, so the lane was free already |
| `startup/waiting-mail` | file, sql | carry + plain pass (sql) | 52618213561 | the typed message reaches one process only, with no Stop, Retry or restart while it is open |
| `conformance/read-failure` | file, sql | carry + plain pass (file) | 52618628099 | no typed message of a person |
| `handled/effect-before-record` | file, sql | carry | 52618628099 | no typed message of a person |
| `handled/record-before-answer` | file, sql | carry | 52618628099 | no typed message of a person |
| `handled/before-effect` | file, sql | carry | 52618628099 | no typed message of a person |
| `handled/side-question` | file, sql | carry | 52618628099 | side questions of a first attempt only, with no Stop |
| `handled/answer-waits` | file, sql | carry | 52618213561 | no restart, Stop or Retry; acceptance ended before Dispatch went away |
| `handled/answer-behind-a-proxy` | file, sql | carry | 52618213561 | no restart, Stop or Retry; acceptance ended before Dispatch went away |
| `handled/burst-admission` | file | carry | 52618628099 | no typed message of a person |
| `handled/over-20000-records` | file, sql | carry | 52618213561 | no typed message of a person |
| `handled/source-collisions` | file, sql | carry | 52618213561 | no typed message of a person |
| `handled/two-routes` | file, sql | carry | 52618213561 | no typed message of a person |
| `handled/side-question-while-away` | file, sql | carry | 52618213561 | side questions of a first attempt only, with no Stop |
| `handled/command-delay-restart` | file, sql | carry | 52618213561 | a typed command, which the repeat line leaves out; no Stop meets it, so the lane was free already |
| `handled/command-delay-store` | sql | carry | 52618213561 | a typed command, which the repeat line leaves out; no Stop meets it, so the lane was free already |
| `follows/two-sessions` | file, sql | carry + plain pass (file) | 52613586043 | no typed message of a person |
| `handled/nats-restore` | file, sql | carry | 52618213561 | no typed message of a person |
| `handled/outage-line` | file, sql | carry | 52618213561 | no typed message of a person |
| `handled/cannot-tell-saves` | file, sql | carry | 52618213561 | each typed message was finished before the restart or the copy, so no hand-over stays open |
| `outage/before-admission` | file, sql | carry + plain pass (sql) | 52618628099 | no typed message of a person |
| `outage/after-exposure` | file, sql | carry | 52618628099 | no typed message of a person |
| `outage/records-silent` | file | carry | 52618628099 | no typed message of a person |
| `outage/old-host-fence` | sql | carry | 52618213561 | no typed message of a person |
| `outage/database-answers-again` | sql | carry | 52618213561 | the typed message reaches one process only, with no Stop, Retry or restart while it is open |
| `outage/line-stops-nothing` | file, sql | carry | 52630659335 | no typed message of a person |
| `upgrade/return-and-back` | file, sql | carry | 52618213561 | each typed message was finished before the restart or the copy, so no hand-over stays open |
| `upgrade/cut-command` | file, sql | carry | 52618213561 | a typed command, which the repeat line leaves out; no Stop meets it, so the lane was free already |
| `follows/restart-backlog` | file, sql | carry | 52618213561 | no typed message of a person |
| `follows/new-session` | file, sql | carry | 52618213561 | no typed message of a person |
| `follows/session-switch` | file, sql | carry | 52618213561 | no typed message of a person |
| `follows/listener-only-topic` | file, sql | carry | 52618213561 | no typed message of a person |
| `follows/role-kept` | file, sql | carry | 52618213561 | no typed message of a person |
| `follows/role-message` | file, sql | carry | 52618213561 | no typed message of a person |
| `follows/role-moved` | file, sql | carry | 52618213561 | no typed message of a person |
| `follows/role-released` | file, sql | carry | 52618213561 | no typed message of a person |
| `follows/role-without-holder` | file, sql | carry | 52618213561 | no typed message of a person |
| `follows/role-claim-refused` | file, sql | carry | 52618213561 | no typed message of a person |
| `follows/access-changed` | file, sql | carry | 52618213561 | no typed message of a person |
| `follows/access-changed-role-moved` | file, sql | carry | 52618213561 | no typed message of a person |
| `lost-record/pi-ended-child` | file, sql | carry | 52657257060 | the main agent's own notice; no Stop, no Retry, and no other session's record |
| `lost-record/pi-child-repeat` | file, sql | carry | 52657198664 | a second copy for a subagent; its path and its repeat line have no changed line |
| `lost-record/pi-child-save` | file, sql | carry | 52660406792 | its path has no changed line. The row is red: the mail came once, with two known faults that go into the small change after part C (dispatch://INFRA-8612/comment/04f03b3c-385a-41b3-80bd-63dd440c46bd) |
| `repeat/killed-after-the-note` | file | carry | 52657198664 | only the same attempt comes back, as a card that had its line at b409 already; no Stop |
| `repeat/killed-before-the-note` | file | carry | 52657198664 | no note is saved at the kill, so nothing counts as a possible repeat; no Stop |
| `handled/burst-admission` | sql | carry | 52657311481 | no typed message of a person, no restart |
| `origin/session-dispatch-collision` | file, sql | carry + plain pass (file) | 52618213561 | the typed message reaches one process only, with no Stop, Retry or restart while it is open |
| `gap/told-on-return` | file, sql | carry + plain pass (file) | 52618213561 | no typed message of a person |
| `expiry/two-losses-quiet-control` | file, sql | carry + plain pass (file) | 52618213561 | no typed message of a person |
| `event-restore/database-restore` | file, sql | carry + plain pass (file) | 52618213561 | no typed message of a person |

## Not in part C's list

- `upgrade/early-return`: the listener's repair, not in C.
- `upgrade/early-return-synthetic-resume-only`: the listener's repair, not in C.
- `conformance/store-unavailable`: the same code path as outage/before-admission.
- `conformance/effect-before-record`: the same code path as handled/effect-before-record.

## What main changed under the rows

These changes came with main and not with part C. I propose no run for them beyond the plain pass and the two other expiry rows, since a moved base restarts no finished phase. The architect agreed for the Oh My Pi pin.

- **Oh My Pi:** `18.18.6-sami.20261226-233647` to `20261229-194819`. Outside tests and the release workflow, the two releases differ by one line, in `packages/coding-agent/src/session/session-handoff.ts`. No row drives a session handoff.
- **Listener:** #2404 (an active and a standby pod), #15973, #16575 and #16732. The b409 expiry rows ran on the listener of main `3395b1b2`. The plain pass uses the candidate's own listener. #2404 also changed when a role's lane starts, and the `follows/role-*` rows keep their result from the older listener: that is a carry over a change of main, not of part C.
- **`envoy-client`:** `launcher-client.ts` changed in form only, and no Pi file imports it. `dispatch-commands/issues.ts` changed the answer to a refused issue.
- **`transcript-messages.ts`:** one more origin name.

## Gaps

- **No listed row drives four of the five repairs:** the lost Stop, "not run" of a message that was typed, the missing repeat line on a Retry, and the held lane. A green run of the list says nothing about them. Four new rows do (`stop/stopped-while-read`, `stop/refused-stop-answer`, `stop/stopped-retry-killed`, `repeat/retry-after-an-unsaved-card`), with b409 as the control. By the architect's word they do not hold the acceptance, and a failure at the pushed head goes to them at once.
- **A Retry that was noted and not accepted before a second kill** comes back on `fed74286` as the person's own words with the repeat line. On `9dea2775` it came back as a card. No row drives it, so no row's expected result changes. It needs a kill and then a second one, or a switch to another session and back. Unit tests of part C cover it.
- **A Stop during a controller session's check, and a Stop during a read that then fails:** no row drives either. Unit tests of part C cover both.
- **Pods:** the two pod rows are the ones whose store or proxy only a pod has. Other schedules allow a pod too, and their runs are local.
- The control of `handled/command-deadline-*` with the deadline off has never run.
- `outage/line-stops-nothing` passed only with the corrected fixture (52630659335). Its first run failed on the fixture.

## The merge of main

`d8a888da` merges main `1f0680d3` into `108a3811`. No row runs again:

- **Part C's own lines** are the same before and after in all 284 files but `packages/contracts/src/dispatch-api-constants.ts`, where a comment was merged by hand.
- **Oh My Pi plugin:** main brings the guard that turns off Oh My Pi's own `ask` tool, picture data for the live view, and a change to the NATS login with a broker token. No row uses that tool or that login.
- **Listener:** log lines, counters, stop handling, and a shortcut that skips a subject with no message. The start position, the expiry walk and the notices decide as before.
- **Dispatch:** the code that sends, retries, stops and accepts moved to `api/core` and decides as before. The outbox has a NATS connection of its own. In this rig it still sends one message at a time.
- An independent reader found no row to run again. It could not read all of Dispatch's sending code, and I read that part. Neither of us read each database migration.

## The last head

`3931362c` stands on `d8a888da`. Two commits came: `eaf4806d` changes two test files, and `3931362c` changes words only. The repeat line now says just that the message may be a repeat, as spec v52 asks, and the text that explains a delivery to the agent is shorter.

- **One row ran again:** `repeat/killed-after-the-note` with files and with SQL, in [52691122168](https://github.com/cybermonklabs/legion/actions/runs/52691122168). Both pass. The driver is `1476b1ac24204853b8df0dc3fdef23909cffa4d2`, which also fails on any advice after the line. This run takes the place of the two carries of that row above.
- **Every other row stays:** the plugin adds the line and never reads it back, and no other row looks at its words.

## The independent read

**On `fed74286`:** a second fresh reader opened each carried row that sends a person's message and restarts or kills the host. It found no carry that must run again, and no row of the Run table that expects a card where the person's own words now come. The reader used the driver `ed04b675`. The final driver differs from it only in the row for a subagent's save.

**On `494bfce5`:** a fresh reader opened every carried schedule and found none that the product diff makes unsound. By its findings, eleven schedules that prove nothing new moved from run to carry, two expiry rows and one burst row moved to run, the fork got a row for the bar's point 6, and wrong reasons were corrected. I checked the deciding claims in the code before I took them over.
