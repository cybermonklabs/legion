# Real Oh My Pi fork proof

Prepared scratch proof only. No build, type check, host, test, container or CI run was performed for these files.
Main owns integration, driver qualification and the remote runs.

## Registration

`driver.sh` copies the owned `host-records-pi-fork.ts` through `integrate-fixtures.py`.
The composed overlay already registers the three selectors.
Do not run `pi-fork-wire.py register` again on that tree.
That command is only for an unwired driver.

The three local schedules need `--base`:

| Selector | Forks | Use |
| --- | --- | --- |
| `lost-record/pi-fork` | main's, then the upgraded one, then the fresh one | The green companion. A failure of one candidate fork does not keep the other from running. |
| `lost-record/pi-fork-upgraded` | main's, then the upgraded one | Control, or a repeat of that fork alone. |
| `lost-record/pi-fork-fresh` | main's, then the fresh one | Control, or a repeat of that fork alone. |

`HOST_RECORDS_PI_STORAGE` must be exactly `file` or `sql`. The fixture refuses a missing value and every other value.
A list that selects `lost-record` with no schedule name runs all three, so name the schedule.

Matrix rows, in the form of `c-fork.txt`. The green companion:

```text
fork-file|pi|e513b78e3ce5e4e8634d380a7c1c4c6afdd88197||HOST_RECORDS_PI_STORAGE=file|lost-record/pi-fork|2241f3a06c071653350891e15129c422a19b8de5
fork-sql|pi|e513b78e3ce5e4e8634d380a7c1c4c6afdd88197||HOST_RECORDS_PI_STORAGE=sql|lost-record/pi-fork|2241f3a06c071653350891e15129c422a19b8de5
```

The controls, for each of the three control commits:

```text
fork-control-upgraded-file|pi|e513b78e3ce5e4e8634d380a7c1c4c6afdd88197||HOST_RECORDS_PI_STORAGE=file|lost-record/pi-fork-upgraded|2241f3a06c071653350891e15129c422a19b8de5
fork-control-fresh-file|pi|e513b78e3ce5e4e8634d380a7c1c4c6afdd88197||HOST_RECORDS_PI_STORAGE=file|lost-record/pi-fork-fresh|2241f3a06c071653350891e15129c422a19b8de5
fork-control-upgraded-sql|pi|e513b78e3ce5e4e8634d380a7c1c4c6afdd88197||HOST_RECORDS_PI_STORAGE=sql|lost-record/pi-fork-upgraded|2241f3a06c071653350891e15129c422a19b8de5
fork-control-fresh-sql|pi|e513b78e3ce5e4e8634d380a7c1c4c6afdd88197||HOST_RECORDS_PI_STORAGE=sql|lost-record/pi-fork-fresh|2241f3a06c071653350891e15129c422a19b8de5
```

`e513b78e` is the main baseline that Main assigned for this comparison. Do not use the older `a42a01bc` instead.
Do not launch these cases on `a284c746e1291d489bf8e5fdcd6be17253790366`: the [architect's repair decision](dispatch://INFRA-8612/comment/2d69c414-1703-437a-91c8-ffa772fadd0b) supersedes it.

## Oh My Pi's version

The driver installs the version that `.omp-pin` names in the composed product, and `derivation.json` and the control's manifest record it.
Read it there, not in this guide or in the workspace, whose `.omp-pin` is older than part C's.
The part C sources read for this guide (`a284c746`, `849cd135` and the uncommitted final tree `ce00627e`) pin `18.18.6-sami.20261226-233647`, and the sources below are of that version:

- [`rpc-mode.ts`](https://github.com/cybermonklabs/oh-my-pi/blob/v18.18.6-sami.20261226-233647/packages/coding-agent/src/modes/rpc/rpc-mode.ts) calls `session.fork`.
- [`AgentSession.fork`](https://github.com/cybermonklabs/oh-my-pi/blob/v18.18.6-sami.20261226-233647/packages/coding-agent/src/session/agent-session.ts) flushes, copies and emits `session_switch` with reason `fork`.
- [`SessionManager.fork`](https://github.com/cybermonklabs/oh-my-pi/blob/v18.18.6-sami.20261226-233647/packages/coding-agent/src/session/session-manager.ts) mints the id, writes `parentSession` and copies the entries under the same ids.

If the repaired product pins another version, read those three again before the run. That version names no journal id, so the fixture takes the session id as the journal id of a binding.

## What a run does

1. Main's released plugin follows two topics, handles mail and a person's message, leaves one topic, follows a third and forks with the real `fork` command. This is the baseline for the topic lists.
2. The upgraded variant starts on main's plugin, handles mail there and resumes the same journal on the candidate. The fresh variant starts on the candidate.
3. Each candidate variant changes its topics and handles mail as in step 1. It must hold real initialization, completion, hand-over and follow-change records. Then it forks.
4. In the program that forked, and again in a new program on the fork's id and journal, the fixture waits for the fork's registration. It then checks the list and the lease and posts mail.
5. The candidate opens the first session with `switch_session`, then the fork, the first session and the fork again.

### Where a topic list comes from

The listener keeps a list for each session, and a start joins that list with the one that the session saved. A session that saved nothing would therefore still pass.
So the fixture deletes the listener's list, and waits until it is empty, at each of these points:

- between main's plugin and the candidate, for the upgraded session. The candidate must then register both of main's topics before any agent changes one.
- between the two programs of the fork. This applies to main's fork too.
- before each `switch_session` of step 5, for the session that opens.

After each deletion the registered list must hold the kept and newest topics and not the left one. `forgotten-lists.jsonl` and `registered-lists.jsonl` have each list.
The listener's NATS consumer keeps its filters after the deletion, so arriving topic mail alone does not show that a list was saved.
In the program that forked, the fork's list comes from that program's memory. There the check shows only that the fork registers the current topics.

The registration wait is one function for main and the candidate: a registration of this session, then the session's own address in the listener's list, then the same list for 2.5 seconds, each within 120 seconds.
No mail is posted to a fork before that wait, the list check and the lease check pass.

### Mail

In each stage of step 4, and once more after the first return in step 5, the candidate's fork gets:

- New direct mail to the fork, shown once and settled, with a completion bound to the fork and to its own line.
- New direct mail to the first session at the same time. The fork gets no frame of it, neither conversation shows it, and it stays unanswered until the first session opens.
- Topic mail on the left, kept and newest topics. The kept and newest must arrive once. The fixture waits for them before it asserts that the left topic brought no frame and no line.

In the two stages of step 4 the fork also gets repeats of mail that the first session handled, and each copied line must still stand once:

- Mail to the session comes once at a new place in the stream and once directly. The upgraded variant includes the message that main's plugin handled before the upgrade.
- Mail on the kept topic comes directly, under that topic's subject.
- One copied message gets its first repeat only in the new program, so a record that the fork made in the first program cannot hide a loss there.

Main's fork gets the same topic mail in both stages of step 4. The fixture imposes none of the record rules on it.

In step 5 the first session must get each message that waited for it, settle repeats of what it handled, and handle one more message. At the end the fork must still show each of its own messages once and none of the first session's new ones.

The person's message is not sent to the fork again, since no route is known by which Dispatch would send it there. The fixture shows only that no repeat comes by itself.

## Order of the record and the `done` answer

Each saved message in the evidence has an `order` field:

| Value | What the run saw |
| --- | --- |
| `file-size` | The journal already held the completion when the `done` answer came. The fixture registers the fork's journal with the relay for this check. |
| `held-save` | PostgreSQL held the completion's save for 2 seconds. In that time the journal had no completion and the relay got no `done`. `completion-held.jsonl` has the frames. |
| `not-observed` | SQL only. The completion is stored after the answer, but the run did not see which came first. |

`not-observed` applies to the person's message and to the mail that waited for the first session. Every other candidate message on SQL is `held-save`.
If PostgreSQL stored a completion past the hold, the fixture refuses.

## Verdicts

A refusal says that the run did not reach the question:

- no `--base`, a placement other than `local`, or a wrong storage value
- a failure of main's baseline fork, of main's session before the upgrade, or of the deletion of a list while no program runs (`Pi fork setup not reached`)
- a fresh session that holds an entry of the older plugin's kinds
- a completion that got past the hold on SQL

Every failure after the candidate's plugin starts is a failure of the run. This includes takeover, leaving and following topics, the person's message, the fork itself and its registration.
`lost-record/pi-fork` refuses only if no candidate variant failed. `variants.jsonl` has the verdict of each one.

## Evidence

Each of `main-released-baseline/`, `upgraded/` and `fresh/` holds:

- `derivation.json`: ids, program, journals, bindings, fork header, copied records, handled mail and the installed version. `exclusive` is true only on SQL, where `leases.jsonl` shows the lease. With files the fixture does not check that one program alone has the session.
- `copy-time-source-topics.json`, `copy-time-fork-topics.json`, `fork-topics.json`: the actual topic lists.
- `in-the-forking-program-*`, `in-a-new-program-*`, `after-the-return-*`: the mail of each stage, with frames and answers. Main's fork has no `*-own-mail.json` and no `after-the-return-*`.
- `registered-lists.jsonl`, `forgotten-lists.jsonl`: each list that the listener had, and each one that the fixture deleted.
- `fork-new-process.json`, `received-done.json`, `received-done-final.jsonl`, and on SQL `leases.jsonl`, `completion-held.jsonl` and `*-sql-rows.json`.
- `before-upgrade-*`, `main-saved-topics-before-upgrade.json` and `takeover.json` for the upgraded variant.
- `before-fork-*`, `fork-created-*`, `final-*`: journals, conversations, records and program output, also after a failure.

`upgraded-topic-comparison.json` and `fresh-topic-comparison.json` hold both lists of each side.

## Controls

Prepare the patches after Main has made the final driver commit:

```bash
W=/legion/workspaces/cybermonklabs/legion/infra-8612
T=/legion/scratch/tmp/tester/later
P=<exact repaired part C commit>
V=<exact qualified driver commit on P>
O=<new scratch directory>
python3 "$T/pi-fork-wire.py" control --repo "$W" --product "$P" --driver "$V" --out "$O"
```

It starts nothing and commits nothing. It writes one patch for each control and `manifest.json`. `--control <name>` prepares only that one.
It refuses a product whose text it does not fit. The texts were read in the final tree `ce00627e`, which had no commit then. Run the command again on the commit.

| Control | What it removes | `lost-record/pi-fork-upgraded` must fail with | `lost-record/pi-fork-fresh` must fail with |
| --- | --- | --- | --- |
| `copied-records-as-own` | the filter in `host-records.ts` that drops another session's records | `The fork in the program that forked to register with the listener` and `Host record belongs to another binding` | the same |
| `saved-list-not-taken-over` | the saved list that takeover writes, in `record-takeover.ts` | `The upgraded session lost topics that it follows` | `The fork in a new program lost topics that it follows` |
| `copied-lines-not-found` | the search for a repeat's line in the conversation, in `host-records.ts` | `Pi fork shows a copied message 2 times in-the-forking-program` | the same |

The text must be in the `reason` of `verdict.json`. These failures are expected from the source. None has been seen.

- **`copied-records-as-own` shows only the registration.** The fork never registers, so no list, mail or repeat check runs. It fits both forms that part C has had: `.map(rebound).filter(...)`, where the rebinding stays, and `.filter(...)` alone. The error reaches the failure through the conversation. After a minute of refused opens the plugin puts it there as an Envoy notice, and the fixture waits 120 seconds and adds the last three lines. `--no-ui` drops the notice to a person.
- **`saved-list-not-taken-over` depends on the deleted lists.** With the listener's list in place it would stay green. The upgraded selector stops at the upgrade, so only the fresh selector shows it for a fork.
- **`copied-lines-not-found` replaces the proposed control that imports no copied lines.** The final tree already imports none for a fork. A repeat there is found by its line in the conversation. On a product that does import them, both rules would find the repeat, so the generator refuses that product.

A control qualifies only if both selectors fail as above in both stores, and `lost-record/pi-fork` is green in both stores on `V`.
A refusal, a missing verdict or another failure does not qualify it.

Main assembles one commit for each control with its private index:

```bash
I=<new private index path>
GIT_INDEX_FILE="$I" git -C "$W" read-tree "$V"
GIT_INDEX_FILE="$I" git -C "$W" apply --cached "$O/pi-fork-<control>.patch"
TREE=$(GIT_INDEX_FILE="$I" git -C "$W" write-tree)
git -C "$W" commit-tree "$TREE" -p "$V" -m 'scratch: Pi fork control <control>'
```

## Not covered

- No control shows that the check on the first session's waiting mail can fail, or the checks after the return.
- Topic mail that came while the first session was closed is in the evidence, but no assertion reads it.
- The first session is not started in a new program after the fork.
- No repeat of the person's message is sent to the fork.
