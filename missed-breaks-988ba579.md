# Breaks that the tests of #14750 miss, at 988ba579

Each row is one deliberate break of the code. The tests named beside it are the ones that should catch it, chosen by reading; no other test was run against it. "Missed" means that all of them still passed. The run is [52267451462, job `mutants`](https://github.com/cybermonklabs/legion/actions/runs/52267451462), with PostgreSQL. Every test passed before the breaks.

**Controls:** `claude-stop-withdraws-stored-row` was caught in that run. On the 58 tests of `packages/envoy-client/src/host`, turning the 72-hour window round and never looking for the row were each caught. Taking the source out of the match (`identity.ts:43`) was not.

**One row proves less:** the relaunch tests of `role-topics.test.ts`, named for `owed-role-topic-dropped`, run only with the Envoy stack on.

| Break | File | What goes wrong for the agent or the person | Tests run | Result |
| --- | --- | --- | --- | --- |
| `lane-order` | `packages/envoy-client/src/host/record-delivery.ts` | Messages of one mailbox no longer wait for the admission of the one before: a later message can start, and show, before an earlier one that still waits. | `records.test.ts`<br>`records-conformance.test.ts`<br>`host-records.test.ts` | missed |
| `pending-copy-wait` | `packages/envoy-client/src/host/record-delivery.ts` | A copy or a Retry of a message that the host is still handling does not wait for that handling: it is decided before the first has a record, and the message shows a second time. | `identity-corrections.test.ts`<br>`records.test.ts`<br>`host-records.test.ts`<br>`envoy.test.ts` | missed |
| `answered-command-event` | `packages/envoy-client/src/host/records.ts` | One event that arrives by two routes shows once: after a `!` command was answered, the plain copy of the same event shows as a card. | `identity-corrections.test.ts`<br>`records-projection.test.ts`<br>`command-delivery.test.ts`<br>`host-records.test.ts` | missed |
| `answered-command-fold` | `packages/envoy-client/src/host/records.ts` | A Retry of a command that ran and was answered is told that the result is unknown, although the person already has its result. | `command-delivery.test.ts`<br>`records-projection.test.ts`<br>`host-records.test.ts`<br>`envoy.test.ts` | missed |
| `window-from-first-show` | `packages/envoy-client/src/host/records.ts` | The 72 hours count from the first showing and not from the last: a third attempt two hours after the second was shown shows the message again. | `identity.test.ts`<br>`identity-corrections.test.ts`<br>`records-projection.test.ts`<br>`host-records.test.ts` | missed |
| `edited-time-lost` | `packages/envoy-client/src/host/frame-identity.ts` | A person's corrected text on the same attempt counts as a repeat of the old text and is answered done without being shown: it is lost in silence. | `identity-corrections.test.ts`<br>`identity.test.ts`<br>`host-records.test.ts`<br>`envoy.test.ts` | missed |
| `titled-sender-takeover` | `packages/envoy-client/src/host/legacy-takeover.ts` | A message of a session with a title ('<uuid> (Reviewer)') that the older plugin showed does not match its repeat after the upgrade, and shows again. | `legacy-takeover.test.ts`<br>`host-records.test.ts`<br>`inbound-card.test.ts` | missed |
| `github-card-takeover` | `packages/envoy-client/src/host/legacy-takeover.ts` | A GitHub event that the older plugin showed is read as a session's mail, does not match its repeat after the upgrade, and shows again. | `legacy-takeover.test.ts`<br>`host-records.test.ts`<br>`consumer-delivery-takeover.test.ts` | missed |
| `rollback-not-read` | `packages/envoy-client/src/host/legacy-takeover.ts` | After a rollback to the older plugin and a second upgrade, what that plugin recorded in between (commands it took, messages a Stop withdrew) is not taken over, so it can come back or run. | `legacy-takeover.test.ts`<br>`host-records.test.ts` | missed |
| `old-stop-forgotten` | `packages/pi-envoy/src/record-takeover.ts` | A message that a Stop withdrew under the older plugin is not handled after the upgrade: when its frame returns, it can reach the agent. | `host-records.test.ts`<br>`envoy.test.ts` | missed |
| `old-shown-time` | `packages/pi-envoy/src/record-takeover.ts` | After the upgrade the 72 hours start at the upgrade and not when the agent saw the message: a person's Retry 73 hours after that is swallowed without a word. | `host-records.test.ts` | missed |
| `late-row-ignored` | `packages/pi-envoy/src/record-runtime.ts` | A stopped message that was told as not known and that Oh My Pi wrote after all is never recorded as shown: a Retry within 72 hours puts it before the agent a second time. | `host-records.test.ts`<br>`envoy.test.ts`<br>`dispatch-user-turn.test.ts` | missed |
| `damaged-entry-is-absent` | `packages/pi-envoy/src/host-records.ts` | 'Cannot read' becomes 'absent': a damaged entry of records is skipped without a word, so the messages and commands it recorded can show or run again. | `host-records.test.ts` | missed |
| `slash-start-not-saved` | `packages/pi-envoy/extensions/envoy.ts` | A `/` command that a crash cut off is ended in silence at its repeat: the person is never told that its result is not known. | `host-records.test.ts`<br>`envoy.test.ts` | missed |
| `owed-role-topic-dropped` | `packages/pi-envoy/extensions/envoy.ts` | A restart while a lost role's topic still drains takes the topic out of the listener's row at once: posts stored before the role left are lost in silence. | `host-records.test.ts`<br>`role-topics.test.ts`<br>`envoy.test.ts` | missed |
| `shutdown-answer-not-saved` | `packages/pi-envoy/extensions/envoy.ts` | A side question that was answered while the session shut down has no record: at the next start its repeat shows as a card although it was answered. | `envoy.test.ts`<br>`host-records.test.ts` | missed |
| `claude-stop-names-shown-message` | `packages/claude-envoy/src/claude-record-delivery.ts` | R11: a Stop reports a person's message as withdrawn although its line is already in the conversation and its record says that it was shown. | `claude-busy-note.test.ts`<br>`claude-record-turns.test.ts`<br>`claude-stop-told.test.ts` | missed |
| `claude-stop-withdraws-stored-row` | `packages/claude-envoy/src/claude-record-delivery.ts` | R11: after a restart, a Stop during the redelivery of a message whose line is already in the conversation records and reports it as withdrawn. | `claude-stop-told.test.ts`<br>`claude-record-turns.test.ts`<br>`claude-busy-note.test.ts`<br>`claude-record-delivery.test.ts` | caught |
| `claude-foreign-withdrawal-untold` | `packages/claude-envoy/src/claude-record-delivery.ts` | Nothing is lost in silence: when the bridge withdraws a person's message and no Stop answer named it, the person is not told that it did not run. | `claude-record-turns.test.ts`<br>`claude-stop-told.test.ts`<br>`claude-busy-note.test.ts`<br>`claude-record-delivery.test.ts` | missed |
| `claude-order-behind-stop` | `packages/claude-envoy/src/claude-record-delivery.ts` | R2: messages of one mailbox show in stored order. While a Stop holds a person's message, a card that came later shows before it. | `claude-record-delivery.test.ts`<br>`claude-record-turns.test.ts`<br>`claude-stop-told.test.ts`<br>`claude-busy-note.test.ts` | missed |
| `claude-pod-rollback-keeps-old-follows` | `packages/claude-envoy/src/claude-record-takeover.ts` | R13: after a pod ran an older image and comes back to this build, a topic that the agent unfollowed under the older image is followed again. | `claude-record-takeover.test.ts`<br>`claude-record-session.test.ts`<br>`claude-host-records.test.ts` | missed |
| `mod-old-store-row-ignored` | `packages/claude-envoy/hooks/mod-writer.ts` | R2 at the upgrade: a person's message that the earlier release wrote into a running turn is not found by the row that the mod's store names, so it shows again as a card. | `mod.test.ts`<br>`mod-record-attribution.test.ts`<br>`claude-record-turns.test.ts`<br>`user-turn-router.test.ts` | missed |
| `claude-unanswered-command-called-failed` | `packages/claude-envoy/src/user-turn-router.ts` | R2: when Claude Code never answers a started command, the person is told that it failed or did not run, although its result is not known and it may have run. | `claude-record-turns.test.ts`<br>`user-turn-router.test.ts`<br>`mod-link.test.ts`<br>`claude-stop-told.test.ts` | missed |
| `pod-host-without-keeper-confirms-locally` | `packages/claude-envoy/src/envoy-channel-server.ts` | R8: in a pod whose launcher offers no save socket, the host confirms records on the pod's own disk and answers done, so a new pod shows the messages again. | `legion-pane-mcp.test.ts`<br>`claude-record-session.test.ts`<br>`claude-record-scope.test.ts`<br>`legion-claim.test.ts` | missed |
| `given-up-message-not-recorded` | `packages/claude-envoy/src/envoy-channel-server.ts` | R2: a message that the host gave up and told the agent about has no record, so a second copy of it shows later as if it were new. | `claude-record-session.test.ts`<br>`claude-record-delivery.test.ts`<br>`codex-record-delivery.test.ts`<br>`envoy-channel-consumer.test.ts` | missed |
| `emptied-record-file-reads-as-new` | `packages/claude-envoy/src/host-file-records.ts` | Cannot read is never absent: an initialized record file that was cut to zero bytes reads as an empty record, so handled messages show again and commands lose their started mark. | `host-file-records.test.ts`<br>`claude-host-records.test.ts`<br>`claude-record-takeover.test.ts`<br>`codex-host-records.test.ts` | missed |
| `codex-quoted-card-counts-as-shown` | `packages/claude-envoy/src/codex/codex-host-records.ts` | Nothing is lost in silence: a card that a person quotes in a message of a hook context is imported as shown, so the real mail with that id never shows. | `codex-host-records.test.ts`<br>`codex-record-takeover.test.ts`<br>`codex-record-delivery.test.ts` | missed |
| `go-save-socket-variable-renamed` | `packages/daemon/internal/launcher/claude_save.go` | R8: the agent process in a pod does not learn the save socket's path, so every Claude Code pod takes no mail. | `launcher:^(TestAClaude\|TestClaude)` | missed |
| `go-records-saved-before-transcript` | `packages/daemon/internal/launcher/claude.go` | Effect first, then the record: a pod that dies between the two saves leaves a record that says handled and a conversation without the line, so the message is lost in silence. | `launcher:^(TestAClaude\|TestClaude)` | missed |
| `go-new-pod-lacks-record-file` | `packages/daemon/internal/launcher/claude.go` | R2 and R11 in a new pod: the saved host records are not put back on the replacement pod's disk, so withdrawn messages, answered side questions and follows are forgotten. | `launcher:^(TestAClaude\|TestClaude)` | missed |
| `go-takeover-acknowledged-before-save` | `packages/daemon/internal/launcher/claude_save.go` | R2: the keeper drops the evidence of an older image's writes before the host's import is saved, so a crash right after it shows the messages of the older image again. | `launcher:^TestClaudeKeeper` | missed |
| `go-stop-withdraws-a-run-input` | `packages/daemon/internal/claudebridge/bridge.go` | R11: a Stop reports withdrawn for an input whose own result says that Claude Code ran turns for it, when only a cancelled row came before that result. | `claudebridge:.` | missed |

## The exact edits

```json
[
 {
  "id": "lane-order",
  "file": "packages/envoy-client/src/host/record-delivery.ts",
  "old": "await bound(predecessor, request.signal);",
  "new": "await bound(Promise.resolve(), request.signal);"
 },
 {
  "id": "pending-copy-wait",
  "file": "packages/envoy-client/src/host/record-delivery.ts",
  "old": "pendingWork.effect.catch(() => undefined),",
  "new": "pendingWork.admitted.catch(() => undefined),"
 },
 {
  "id": "answered-command-event",
  "file": "packages/envoy-client/src/host/records.ts",
  "old": "if (at !== undefined || completion.outcome.kind === \"answered-command\") {",
  "new": "if (at !== undefined) {"
 },
 {
  "id": "answered-command-fold",
  "file": "packages/envoy-client/src/host/records.ts",
  "old": "if (key !== undefined && completion.outcome.kind === \"answered-command\") {",
  "new": "if (key === \"\" && completion.outcome.kind === \"answered-command\") {"
 },
 {
  "id": "window-from-first-show",
  "file": "packages/envoy-client/src/host/records.ts",
  "old": "if (previousAt === undefined || at > previousAt) recentByCommandKey.set(key, completion);",
  "new": "if (previousAt === undefined || at < previousAt) recentByCommandKey.set(key, completion);"
 },
 {
  "id": "edited-time-lost",
  "file": "packages/envoy-client/src/host/frame-identity.ts",
  "old": "\"payload\"), \"edited_at\");",
  "new": "\"payload\"), \"editedAt\");"
 },
 {
  "id": "titled-sender-takeover",
  "file": "packages/envoy-client/src/host/legacy-takeover.ts",
  "old": "sender: card.sessionId ?? card.from,",
  "new": "sender: card.from,"
 },
 {
  "id": "github-card-takeover",
  "file": "packages/envoy-client/src/host/legacy-takeover.ts",
  "old": "  github: true,\n",
  "new": "  gitlab: true,\n"
 },
 {
  "id": "rollback-not-read",
  "file": "packages/envoy-client/src/host/legacy-takeover.ts",
  "old": "(old.position === undefined || source.position > old.position)",
  "new": "(old.position === undefined || source.position < old.position)"
 },
 {
  "id": "old-stop-forgotten",
  "file": "packages/pi-envoy/src/record-takeover.ts",
  "old": "if (typeof id === \"string\" && id !== \"\") settled.add(id);",
  "new": "if (typeof id === \"string\" && id === \"\") settled.add(id);"
 },
 {
  "id": "old-shown-time",
  "file": "packages/pi-envoy/src/record-takeover.ts",
  "old": "confirmedAt: writtenAt(stored, now),",
  "new": "confirmedAt: now,"
 },
 {
  "id": "late-row-ignored",
  "file": "packages/pi-envoy/src/record-runtime.ts",
  "old": "if (saved.outcome.kind !== \"stop-not-known\" || saved.displayEffect !== undefined) continue;",
  "new": "if (saved.outcome.kind !== \"stop-not-known\" || saved.displayEffect === undefined) continue;"
 },
 {
  "id": "damaged-entry-is-absent",
  "file": "packages/pi-envoy/src/host-records.ts",
  "old": "into.failure = unavailable(\"an entry of host records holds no list of records\");",
  "new": "into.used = true;"
 },
 {
  "id": "slash-start-not-saved",
  "file": "packages/pi-envoy/extensions/envoy.ts",
  "old": "      command: turn.body,\n      state: \"started\",\n",
  "new": "      command: turn.body,\n      state: \"queued\",\n"
 },
 {
  "id": "owed-role-topic-dropped",
  "file": "packages/pi-envoy/extensions/envoy.ts",
  "old": "for (const topic of Object.keys(restored.position?.ended ?? {})) drainingFollows.add(topic);",
  "new": ""
 },
 {
  "id": "shutdown-answer-not-saved",
  "file": "packages/pi-envoy/extensions/envoy.ts",
  "old": "void owner.records.complete(identity, outcome).catch(() => undefined);",
  "new": "void identity;"
 },
 {
  "id": "claude-stop-names-shown-message",
  "file": "packages/claude-envoy/src/claude-record-delivery.ts",
  "old": "if (held) saved.add(entry.id)",
  "new": "if (held || entry.inEffect) saved.add(entry.id)"
 },
 {
  "id": "claude-stop-withdraws-stored-row",
  "file": "packages/claude-envoy/src/claude-record-delivery.ts",
  "old": "if ((await placed()) || notKnown !== undefined) return false",
  "new": "if (notKnown !== undefined) return false"
 },
 {
  "id": "claude-foreign-withdrawal-untold",
  "file": "packages/claude-envoy/src/claude-record-delivery.ts",
  "old": "if (namedByStops.delete(entry.id)) return outcome",
  "new": "if (namedByStops.delete(entry.id) || outcome.reason !== \"\") return outcome"
 },
 {
  "id": "claude-order-behind-stop",
  "file": "packages/claude-envoy/src/claude-record-delivery.ts",
  "old": "const run = admitting.then(async (): Promise<RecordedOutcome> => {",
  "new": "const run = Promise.race([admitting, Promise.resolve()]).then(async (): Promise<RecordedOutcome> => {"
 },
 {
  "id": "claude-pod-rollback-keeps-old-follows",
  "file": "packages/claude-envoy/src/claude-record-takeover.ts",
  "old": ": { kind: \"replace\", topics: rememberedTopics(topics) }",
  "new": ": { kind: \"retain\" }"
 },
 {
  "id": "mod-old-store-row-ignored",
  "file": "packages/claude-envoy/hooks/mod-writer.ts",
  "old": "recorded.as !== \"row\"",
  "new": "recorded.as !== \"prompt\""
 },
 {
  "id": "claude-unanswered-command-called-failed",
  "file": "packages/claude-envoy/src/user-turn-router.ts",
  "old": "const unanswered = told === undefined",
  "new": "const unanswered = told === null"
 },
 {
  "id": "pod-host-without-keeper-confirms-locally",
  "file": "packages/claude-envoy/src/envoy-channel-server.ts",
  "old": "pane?.launcherSaves === true ||",
  "new": ""
 },
 {
  "id": "given-up-message-not-recorded",
  "file": "packages/claude-envoy/src/envoy-channel-server.ts",
  "old": "if (!(await ledger.liveFailed(sessionId, envelope, error))) return false",
  "new": "if (!(await ledger.liveFailed(sessionId, envelope, error))) return false\n                if (envelope !== undefined) return true"
 },
 {
  "id": "emptied-record-file-reads-as-new",
  "file": "packages/claude-envoy/src/host-file-records.ts",
  "old": "if (secret === undefined && (initialized || pending.length !== 0))",
  "new": "if (secret === undefined && pending.length !== 0)"
 },
 {
  "id": "codex-quoted-card-counts-as-shown",
  "file": "packages/claude-envoy/src/codex/codex-host-records.ts",
  "old": "(block, index) => person === -1 || index < person || readCardMark(block) !== undefined,",
  "new": "(block, index) => person === -1 || index >= 0 || readCardMark(block) !== undefined,"
 },
 {
  "id": "go-save-socket-variable-renamed",
  "file": "packages/daemon/internal/launcher/claude_save.go",
  "old": "claudeSaveSocketVariable = \"LEGION_CLAUDE_SAVE_SOCKET\"",
  "new": "claudeSaveSocketVariable = \"LEGION_CLAUDE_SAVE_SOCK\""
 },
 {
  "id": "go-records-saved-before-transcript",
  "file": "packages/daemon/internal/launcher/claude.go",
  "old": "return [...]*keptFile{k.transcript, k.record, k.hostRecords}",
  "new": "return [...]*keptFile{k.hostRecords, k.record, k.transcript}"
 },
 {
  "id": "go-new-pod-lacks-record-file",
  "file": "packages/daemon/internal/launcher/claude.go",
  "old": "if err := writeRestored(f.path, row); err != nil {",
  "new": "if f == k.hostRecords {\n\t\t\treturn nil\n\t\t}\n\t\tif err := writeRestored(f.path, row); err != nil {"
 },
 {
  "id": "go-takeover-acknowledged-before-save",
  "file": "packages/daemon/internal/launcher/claude_save.go",
  "old": "if err := k.confirm(ctx, nil, request.Checkpoint.RecordsThrough); err != nil {",
  "new": "if err := k.confirm(ctx, nil, nil); err != nil {"
 },
 {
  "id": "go-stop-withdraws-a-run-input",
  "file": "packages/daemon/internal/claudebridge/bridge.go",
  "old": "if matches && res.numTurns > 0 {",
  "new": "if matches && res.numTurns < 0 {"
 }
]
```
