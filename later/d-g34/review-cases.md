# Rows for the review's cases of part D

These rows drive a real packed Codex 0.171.0. They are written for the product at `a4de762f7048e7dbe75f596426b2956a81f5b22b` and the driver at `30cb831d0a8f316223c2942ec2ea4e527e7540fa`. The requirements are `dispatch://INFRA-8612/spec@v50`, and the checks are `dispatch://INFRA-8612/artifact/verification-md@v44`.

No row was run, built or type-checked here. "Red at `a4de762f`" below is a reading of the source.

## Files

Put these files into `scripts/e2e/lib/` of the driver.

| File | What it is |
| --- | --- |
| `host-records-codex-review-cases.ts` | New. All rows of this document. Row 1 is the copy in `d-g1/` with the reader's patch. |
| `host-records-codex-schedules.ts` | The copy from `d-moved-mail/`, with one line more for each row. It also exports `codexCases`, which nothing used. |
| `host-records-codex-scenarios.ts` | The copy from `d-moved-mail/`, with one import and one `case` more for each row. |

The rows also need `host-records-codex-moved-mail.ts` from `d-moved-mail/`, because the two registration files name both sets. No helper file was changed.

## How to run one row

```
bash scripts/e2e/host-records-relay.sh --host codex --case <case> --schedule <name> --evidence-dir <new directory>
```

`HOST_RECORDS_CODEX_LAYOUT_FILE` must be unset. A row that says "needs the base" also takes `--base a42a01bc43a6fd2a63a8c226335e6c8e3605a841`.

A run that does not reach its case ends as a refusal, which says nothing about the product. Each row writes what it saw to a `.jsonl` file before it judges it. It counts the message's own words over all rollouts, so two copies in one line are two.

| # | Row | Needs the base | Red at `a4de762f`, by reading |
| --- | --- | --- | --- |
| 1 | `handled/worker-plugin-restart` | | yes |
| 2 | `upgrade/source-event-under-another-envelope` | yes | yes |
| 3 | `upgrade/queue-history-unreadable-once` | yes | yes |
| 4 | `follows/resume-hook-cut` | | yes |
| 5 | `handled/worker-killed-before-the-add` | | yes |
| 6 | `handled/pod-thread-archived-queued`, `handled/pod-thread-deleted-queued` | | no, green |

In every row a repeat that the plugin answers with `nak` is sent again, up to three times (twice in row 1), because a `nak` alone proves nothing. A row that passes has also seen that Codex's own queue holds no further copy.

Each row judges its counts as soon as it can see them. Only then does it save captures, ask Dispatch or send further messages. A later step that is refused therefore cannot replace the row's own sentence. The runner still saves the `final` capture of a row that failed.

## 1. `handled/worker-plugin-restart`

A Legion worker's card waits in Codex's own queue while the whole Codex app server is killed. After the resume the relay brings the card again before Codex has run it. The card must show once.

### Why the whole app server, and not the plugin alone

Codex 0.171.0 does not start a dead MCP server again by itself. It replaces a closed MCP client only while it publishes a new MCP runtime (`reusable_client` in `codex-mcp/src/connection_manager.rs`). It publishes one only for a named reason (`core/src/session/mcp.rs`, `mcp_refresh.rs`), and a server's death is not one. One reason is raised at each turn's start, but only with the feature `executor_capability_discovery_v2`, which is off by default (`features/src/lib.rs`). So a plugin killed alone stays dead in a real session, and this sequence is the row. This is a reading of Codex's source; no run confirms it yet.

### Steps

1. The real `legion codex-bridge` starts the packed Codex as an implementer. One turn runs, the plugin registers, and one ordinary card shows once.
2. A turn is held at the model. Two cards come: `ahead`, then `card`. Both stand in Codex's own queue, in that order.
3. Everything of the worker is killed: bridge, app server, plugin and role program.
4. The bridge resumes the thread as launch 2. Codex runs `ahead` by itself, and the model's answer to it is held. The plugin registers, because its session record is written at that first turn.
5. The relay brings `card` again. The listener's own copy is used if the plugin takes one within 45 seconds. Otherwise the row sends the same frame again, at its own place in the stream. The row waits until the plugin has answered, and then until the repeat is queued or settled, or 20 seconds have passed. A repeat that came back with `nak` is sent again, twice at most.
6. The held answer is released. The row waits for the card's line, for an empty queue and for a quiet time of 20 seconds, and counts. It gives the listener 180 seconds for a copy that the plugin settles.

### Sentences, in the order of judgment

| Sentence | Meaning |
| --- | --- |
| `A Legion worker's card that waited in Codex's own queue over a kill was lost: no conversation shows it after the resume` | Lost. |
| `A Legion worker's card that waited in Codex's own queue over a kill showed <n> times after the resume` | **Red at `a4de762f`**, with `<n>` = 2. |
| `A Legion worker's card showed after the resume, and one more copy of it still waits in Codex's own queue` | A second showing is still to come. |
| `The card that Codex ran first after the resume showed <n> times` | The other card repeated. |
| `The resumed worker showed the card and settled no copy of it` | The relay would bring it again for ever. |

### Why it is red at `a4de762f`

A worker's card carries a delivery key (`codex-server.ts`, `codexCardNotifier`). With a delivery key, `codex-delivery.ts` never asks `isWithCodex`, and hands the card to Codex at once, also during a turn. `codex-takes.ts` records what it gives to Codex only without a relay binding: `const shown = relay === undefined ? named : undefined`. So nothing says that Codex already has the card. The repeat is submitted under a new random client id, Codex does not compare the two, and both queue items run.

### It refuses when

- `HOST_RECORDS_CODEX_LAYOUT_FILE` is set, or the stack built no `legion`.
- The bridge does not start, refuses a prompt or resumes another thread, or the plugin does not register.
- The worker does not show an ordinary card once from Codex's own queue.
- Codex's queue does not hold exactly `ahead`, `card` before and after the kill, or one of them already stands in a conversation.
- The plugin has answered `done` for a waiting card.
- Codex does not run `ahead` by itself after the resume, or `card` no longer waits when the plugin has registered.
- The plugin does not take the repeat, or the card's line stands before it did.

### The control

The repair does not exist yet. The rule that a control must break: a worker's card leaves a durable trace before Codex gets it, and a repeat looks at that trace. Two one-line controls follow from it. Either one must turn the repaired product red with the second sentence:

- In `codex-takes.ts`, bring back `const shown = relay === undefined ? named : undefined`.
- In `codex-delivery.ts`, bring back `deliveryKey === undefined &&` before the call of `isWithCodex`.

### What is not real

- **The daemon.** A small HTTP server in the row answers the claim routes. The real daemon needs an issue store and a workflow. It gives the role program a live claim that owes work, and says nothing about cards.
- **What the launch script makes.** The row writes the Codex home, `config.toml`, the marketplace directory, the receipt directory, the role's key and the boot token. In a pod a shell script (`codexStartup` in `packages/daemon/internal/runtime/codex.go`) and the launcher make them, and no `legion` command does that alone.
- **The worker's shell guard and its `legion` tool server.** Both are left out. The proof's model calls neither.
- **The role program** runs from the source tree of the product, not from a bundle. A run for Codex builds only the Codex plugin, and the bundled role program is part of the Claude plugin.

The bridge, Codex, its queue, the installed plugin and its hooks, the listener, NATS and Dispatch are the real ones. The bridge writes the thread marker, and the role program writes the claim and the role receipt.

## 2. `upgrade/source-event-under-another-envelope`

Today's release shows a GitHub event and a Slack event of topics that the session follows. After the upgrade each event comes in another envelope, with the same source, source event id and dedupe key. Neither may show again.

### Steps

1. Today's release follows one GitHub topic and one Slack topic. One event comes on each, shows once and is settled. The older release itself writes the card and its ledger.
2. The host is killed, the new build is installed, and Codex resumes.
3. Each event is published again on its topic, in an envelope with a new event id.
4. The row judges the two events.
5. Then a new event is published on each topic, with another source event id and key. It must show once, so the row knows that the session still gets mail. The first two are counted once more.

### Sentences, in the order of judgment

| Sentence | Meaning |
| --- | --- |
| `An event that today's release had shown came in another envelope after the upgrade and showed again: github <n> times, slack <n> times` | **Red at `a4de762f`**, with 2 for both. |
| `A further copy of an event still waits in Codex's own queue after the upgrade` | A second showing is still to come. |
| `The upgraded session settled no copy of an event that came in another envelope` | The relay would bring it again. |
| `A new event on a followed topic did not show once after the upgrade: github <n> times, slack <n> times` | The row's own check of delivery. |
| `A further copy of a new event still waits in Codex's own queue after the upgrade` | A second showing is still to come. |

### Why it is red at `a4de762f`

The takeover names an older card by what the card prints: its source and its event id (`identityFromCard`, called in `listLegacyRows` of `codex-host-records.ts`). The older ledger also holds the dedupe key, which names the source event. The Codex takeover reads that ledger only for follows and the relay's place, not for the key. So the second envelope shares no name with the older card. Pi's takeover does add the key (`legacyCardIdentity`).

### It refuses when

- The run has no `--base`, or another base, or `HOST_RECORDS_CODEX_LAYOUT_FILE` is set.
- Today's release does not show an event once, or does not write its key into its ledger, or already wrote the new records.
- An event does not come in the envelope that the row published.

### The control

The rule that a control must break: the takeover joins the key of the older ledger to the card with the same event id. The control lets the takeover use `identityFromCard` alone again, as `codex-host-records.ts` does today.

### What is not real

The row publishes the events itself, with the subjects and fields that GitHub and Slack events have. No GitHub or Slack takes part.

## 3. `upgrade/queue-history-unreadable-once`

Today's release queues a person's message, and Codex shows it. The new build cannot read the queue history of that message at its first start only. Then the message comes again. It must not show again.

### The older plugin must stop before it sees the line

Today's release also writes a take marker once its plugin sees the message's line. With that marker, `a4de762f` finds the line by its words, refuses the repeat, and does not show it again. The row would then be green. So the row stops the older plugin as it starts `codex queue`. Codex runs the queued message by itself, and the plugin is killed without having seen the line. The review's unit test has the same state: an accepted message, a queue history, and no marker.

### Steps

1. Today's release shows and settles one ordinary card. The row waits until the session owes the stream no answer, and only then pauses the stream's consumer of its mail.
2. A person sends the message through Dispatch. The stream stores it and keeps its copy. The row gives the session the stored message with its own subject, place, time and stream id.
3. `codex queue` is stopped at its start, the older plugin is stopped, and `codex queue` goes on. The message shows once from Codex's own queue. The host is killed.
4. The history file `sent/<digest>.json` is replaced by a link to an empty directory. The new build is installed and started. The row waits until Codex's log says that the plugin could not read it.
5. The row checks that the paused consumer is still the same one and still paused, and that no copy came. One rename puts the file back, and the row checks both again.
6. The mail is released, and the stream gives its own copy. If the plugin takes none in 45 seconds, the row sends the same frame.
7. The host is started again, and the message comes once more.
8. A new person's message must show once.

### Why the mail is held before the message is sent

At `a4de762f` the listener normally keeps a consumer that owes no answer, and its pause with it (`keepAtFloor` in `packages/envoy/internal/bus/session_consumers.go`). A consumer that is owed one can be deleted and made again at the next start (`recreateBeforeKeep`, `restartAtFloor`), and the new one is not paused. The message would then come while the file cannot be read.

A repaired build may go on without the file, or wait until it can read it. The row allows both.

### Sentences, in the order of judgment

| Sentence | Meaning |
| --- | --- |
| `The upgraded session did not register once its queue history could be read again` | A build that waits for the file never goes on. |
| `A person's message that today's release had queued and shown showed <n> times, because its queue history could not be read at the first start of the new build` | **Red at `a4de762f`**, with `<n>` = 2. |
| `A person's message that today's release had shown waits in Codex's own queue once more after the upgrade` | A second showing is still to come. |
| `The upgraded session settled no copy of the message that today's release had shown` | The relay would bring it again. |
| `A person's message that today's release had shown showed <n> times after a later restart` | The takeover of a later start lost it. |
| `A person's message that today's release had shown waits in Codex's own queue once more after a later restart` | As above, after the restart. |
| `A new person's message showed <n> times after the upgrade` | The row's own check of delivery. |

### Why it is red at `a4de762f`

`sentRuns` in `codex-inbox.ts` skips a file that it cannot read, and its caller cannot tell. The takeover then records the message as accepted, without a line, and records itself as done. Nothing in that process reads the file again. The repeat matches neither a completion nor a line, so it is delivered.

### It refuses when

- The base is missing or another one, or `HOST_RECORDS_CODEX_LAYOUT_FILE` is set.
- The row did not stop `codex queue` at its start, or the message did not show once from Codex's own queue.
- Today's release wrote no history or no acceptance for the message, or it wrote a take marker, or it already settled the message.
- The new build does not say that it cannot read the file.
- The hold of the mail did not last, or the message came again before the file was back.

### The control

The rule that a control must break: a takeover that could not read a part of the queue history is not finished, and the part is read before a repeat is decided. The control brings back the bare `continue` in the `catch` of `sentRuns`.

### What is not real

- The link to a directory in place of the file. It gives a real read error (`EISDIR`) also to root, which file modes do not. A link can be replaced by one rename, so no build can meet a missing or half-written file.
- The first copy of the message comes from the row, not from the listener. The repeat after the release is the stream's own.

## 4. `follows/resume-hook-cut`

A person goes from session A back to session B with `/resume` and types. The prompt hook ends between its two writes: the process record names B, and the handoff still names A. The next prompt in B must finish the move.

### How the hook is cut

The handoff's write fails; the hook is not killed. Before the hook writes the handoff it removes `sessions/<pid>/forked-from` (`writeSessionHandoff` in `session-identity.ts`). The row puts a directory at that path for the first prompt only. The removal fails, the hook reports it and ends, and the record is already written. The two files are then as after a kill between the writes. A kill at exactly that point would need a pause inside the hook, because one write follows directly on the other.

### How the row knows that the hook was cut

Codex drops what a hook prints when the hook ends with status 0, and this hook always does. So the row listens itself. After the install it puts a small script in front of the prompt hook in the installed `hooks.json`. The script copies the hook's input and error output to `prompt-hook/`, and then becomes the hook's own command. The host's own trust step approves the changed file. The driver does the same for the tool hook (`host-records-codex-dropped-hook.ts`).

The row goes on only when all of this holds:

- The hook ran for the first prompt, and Codex gave it session B.
- The handoff still names A.
- The record names B.
- The hook itself said that it could not record that this Codex went back to the session.

A hook that never ran, or that returned early, does not meet all four, and the row refuses. The row also refuses a repaired hook that writes the handoff first: such a hook fails before its first write, so nothing cuts it. A repair of that kind needs another cut, at its second write.

### Steps

1. Session B shows a card. `/new` starts session A, which shows another. B stays loaded, so the resume runs only the prompt hook.
2. `/resume` goes back to B. The first prompt runs with the directory in place, which is then removed. The row checks both files.
3. A second prompt runs in B. The row waits 60 seconds for B's registration.
4. Once B is registered, a card is sent to B, and then a side question to A.

### Sentences, in the order of judgment

| Sentence | Meaning |
| --- | --- |
| `The session that a person went back to was not registered after the next prompt, because the first prompt's hook had ended between its two writes` | **Red at `a4de762f`**. |
| `Mail for the session that a person went back to did not show there` | B is registered and gets no mail. |
| `Mail for the session that a person went back to showed <n> times, in <places>` | Shown twice, or in another conversation. |
| `Mail for the session that a person went back to waits in Codex's own queue once more` | A second showing is still to come. |
| `A side question to the session that the person left was asked in the conversation that the person went back to` | The plugin asks in the wrong conversation. |

The row ends at the first sentence that is true. A red run at `a4de762f` therefore sends no mail and asks no side question.

### Why it is red at `a4de762f`

`codex-prompt-hook.ts` returns at once when the record already names the session. After the cut it does so at every later prompt in B, and the handoff stays on A. The plugin registers the session that the handoff names. It asks side questions in the thread that the record names (`runningSession()` in `codex-server.ts`). So A stays registered, B is not, and a question to A is asked in B's conversation.

### It refuses when

- Before the resume the two files do not both name A, or B is still registered, or `forked-from` already exists.
- The terminal does not show B's conversation after `/resume`.
- The plugin's prompt hook is not one `bun` command.
- After the first prompt nothing shows that the hook was cut, as described above.

### The control

The rule that a control must break: the prompt hook leaves early only when both files name the session. The control brings back `record.session_id === session_id` as the only condition.

## 5. `handled/worker-killed-before-the-add`

A person's message comes to a Codex that runs as a Legion worker. The plugin has written its handoff as `attempted`, and dies before Codex has the input. Legion starts the worker again, and the message comes again. It must show once, and Dispatch must hold it as delivered.

### How the plugin is held, without a change of the product

The plugin reaches Codex over the bridge's private Unix socket. The row renames that socket and puts a proxy in its place, which passes every byte on. It keeps back one frame: the `thread/queue/add` of this message. The plugin commits `attempted` before it sends that frame (`codex-cli.ts`, `admission.attempt`). While the frame is kept, the row kills the worker. So the plugin has sent the add, and Codex never got it. What stays on disk is the same as when the plugin dies just before the send: `attempted`, and no entry in Codex's queue.

A hold inside the product would need a pause between `admission.attempt(…)` and `send({ id: 2, method: "thread/queue/add" … })` in `queueCodexRelayDelivery`. The row does not need it.

### Steps

1. The worker starts as in row 1. The proxy is put in place, and one person's message passes it, shows once and is held by Dispatch as delivered.
2. The next person's message is held at its add, and everything of the worker is killed. The row checks the handoff and Codex's queue.
3. The bridge resumes the thread as launch 2. A turn runs, as Legion starts one, and the plugin registers.
4. The message comes again: the listener's own copy, or the same frame sent by the row.

### Sentences, in the order of judgment

| Sentence | Meaning |
| --- | --- |
| `A person's message to a Legion worker never came after a kill before the add` | **Red at `a4de762f`**. |
| `A person's message to a Legion worker showed <n> times after a kill before the add` | A repair that adds it twice. |
| `A person's message to a Legion worker showed after the kill, and one more copy of it still waits in Codex's own queue` | A second showing is still to come. |
| `The worker showed the person's message after the kill and settled no copy of it` | The relay would bring it again. |
| `The worker showed the person's message, and Dispatch does not hold it as delivered: <state>` | Dispatch's attempt is not sent and accepted, or it was withdrawn. |

### Why it is red at `a4de762f`

After the restart only handoffs at `prepared` are taken up again (`readPreparedCodexHandoffs`). The repeat finds the handoff at `attempted`, does not stage it (`planHandoff` in `codex-server.ts`), and waits for a line that Codex never writes. The plugin answers `received` and nothing more.

The plugin accepts the message on Dispatch before it gives it to Codex. So Dispatch holds the message as accepted while nobody has seen it. The row notes that state at the add (`dispatch-at-the-add`). The Dispatch sentence can therefore catch only a repair that makes the state worse.

### It refuses when

- One of the setup refusals of row 1 holds.
- The ordinary message does not show once, does not pass the proxy, or is not held by Dispatch as delivered.
- After the kill the handoff does not stand at `attempted`, or Codex has the message in its queue or in a conversation.
- The bridge resumes another thread, or the plugin does not take the repeat.

### The control

The rule that a control must break: a handoff at `attempted` that neither Codex's queue nor the conversation holds becomes `prepared` again. The control lets the recovery read only `prepared` again.

### What is not real

The limits of row 1, and the proxy.

## 6. `handled/pod-thread-archived-queued` and `handled/pod-thread-deleted-queued`

In a pod's Codex a message waits in the older thread's own Codex queue. The thread is archived, or deleted, and a new thread takes over the pod's session. The queue of such a thread counts as empty, so the message must show once, in the new thread. Both rows share one function.

The row does not bring the old thread back. The message may show there too once a person takes the thread out of the archive, and the row never fails for that. It notes whether the older queue still holds the message (`waitsInTheOlderThread`).

### Steps

1. The older thread's turn is interrupted, so Codex runs nothing from its queue. A card comes and waits there.
2. Codex is killed, and an app server of the same Codex archives or deletes the thread.
3. Codex starts with a new thread. The message comes again, and the row judges it. Then it comes once more, and the row judges it again.

### Sentences, in the order of judgment

`<went>` is `archived` or `deleted`.

| Sentence | Meaning |
| --- | --- |
| `A message that waited in the queue of a thread that a person <went> was lost: the new thread does not show it` | Lost. |
| `A message that waited in the queue of a thread that a person <went> showed outside the new thread` | The older thread ran it. |
| `A message that waited in the queue of a thread that a person <went> showed <n> times in the new thread` | Repeated. |
| `The new thread showed the message and settled no copy of it` | The relay would bring it again. |
| `The new thread showed the message, and one more copy of it still waits in that thread's own queue` | A second showing is still to come. |
| `The new thread settled no copy of a later repeat of the message` | The relay would bring it for ever. |

### Why it is green at `a4de762f`

The new thread's plugin finds its record that the message went to the older thread, and asks Codex for that thread's queue. Codex answers `session … is archived` or `thread not found`. The queue reader in `codex-cli.ts` takes both as an empty queue. The older turn does not run, so after two looks the message counts as lost there, and it goes to the new thread. The plugin first gives a message 30 seconds after it was queued, so the row waits long enough for that.

### It refuses when

- The message does not wait in the older thread's queue, or already shows, or is already settled.
- Codex did not archive or delete the thread, or the pod's session did not go on in a new thread.
- The new thread's plugin does not take a repeat.

### The controls

These are lines of today's product, in `find` of `codexQueueReader` (`codex-cli.ts`). Without the line the look fails each time, the message waits for ever, and the row fails with its first sentence.

- Archived: remove the condition `said.startsWith(… is archived.)`.
- Deleted: remove the condition `said === … thread not found: …`.
