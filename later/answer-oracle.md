# Scratch answer-oracle repair

The scratch oracle now distinguishes an unfinished saved answer from a completed refusal.
Codex and Claude Code must retain their original answer debt after each unfinished crash, and Dispatch must hold exactly that answer after the fixture opens the gate for recovery.
This changes no product code or semantics.
No build, host, test, formatter, type check, or CI query ran in this slice.
The parent owns qualification on the final heads.

## Files and provenance

Only these new scratch files were written:

- `later/host-records-answers.ts`: copied byte-for-byte from `later/side-answer-source/5e701349/scripts/e2e/lib/host-records-answers.ts`, then edited.
- `later/host-records-answers.md`: copied from `frozen-driver/scripts/e2e/docs/lib/host-records-answers.md`, then edited.
- `later/host-records-codex-answers.ts` and `later/host-records-claude-answers.ts`: copied from the corresponding frozen-driver adapters, then given `savesAnswers: true`.
- `later/host-records-dispatch-gate.ts`: copied from the frozen-driver gate, then given capture of the actual HTTP `idempotency-key` on each answer try.
- `later/answer-oracle.md`: this explanation.

All paths here are relative to `/legion/scratch/tmp/tester` unless another root is named.
The immutable assembled source is commit `5e701349bd6419d2d8ecf7950faea684a38d6226`.
The control source is `41bd962bd470693bb53050638da80224403e18c0`.
No product file, `wire.py`, `driver.sh`, or another worker's file was edited.
The existing driver copies the TypeScript overlay; the documentation overlay belongs at `scripts/e2e/docs/lib/host-records-answers.md` when the parent assembles it.

## Source changes

### Read the stopped host's durable state

`hasSavedAnswer` reads the existing `AnsweringSession.records()` interface after the host stops, inside the existing restart callback.
It does not start another scenario or change the fault schedule.
For the target message it:

1. Requires zero completion records at this unfinished cut.
2. Looks at the latest `owed` record.
3. Requires the presence of answer debt to equal the adapter's declared `savesAnswers` contract.
4. On a host that saves answers, requires that debt's body to equal the first outgoing answer and its nonempty request key to equal that first request's actual HTTP `idempotency-key`.
5. For a command, requires the saved `command_outcome` to remain `ran`.

Codex and Claude Code declare `savesAnswers: true`; a missing debt therefore fails immediately instead of selecting a weaker reply expectation.
Oh My Pi keeps the default false contract.
The parent confirmed that its final C head `6c694e78` has no `owed` answer-debt path.
A started command without answer debt on that host follows the pre-existing unknown-result expectation, not a second execution.

### Check every unfinished recovery cut, not recorded refusals

`killedBeforeNotice`, `killedBeforeRecord`, and the fifth `killedWhileHeld` cut now check the stopped host's debt against its declared persistence contract before reopening the gate.
All three log the observed debt as `savedAnswer` in their existing `answers.jsonl` row.
The gate still opens before the replacement starts.

`assertAnswers` derives its unfinished saved-answer requirement from the adapter declaration, then requires the observed debt to match.
It requires exactly `[originalAnswer]` when either Dispatch already stored that answer or the host is declared to save answers.
For required saved debt, it also checks every captured send: the body and actual HTTP request key stay identical, and a command keeps `command_outcome: "ran"`.
It accepts neither a different answer nor multiple retained replies.
A saved command result cannot pass as “not known.”

For a completed refusal, `killedAfterRecord` passes `wasRecorded: true` and no saved-debt exception.
Its required reply count stays zero.
Only the host declared not to save answers uses the crash fallback: a refused, unrecorded command requires exactly one unknown-result reply with no second execution, and a refused side question keeps the previous zero-reply expectation.
The fallback cannot accept missing debt on Codex or Claude Code.

The existing exact counters are unchanged:

| Cut | Notices | Completions | Executions |
| --- | ---: | ---: | ---: |
| Held response, then kill | 0 | 1 | 1 |
| After completion | 1 | 1 | 1 |
| After notice, before completion | 1 | 1 | 1 |
| While the notice is kept back | 1 | 1 | 1 |

The fourth message still checks zero completions and one execution before the kill.
Its pre-kill notice check still permits zero only for a host whose adapter queues notices; after recovery it still requires exactly one notice.

### Correct the shared documentation

The documentation now describes the second cut as a kill while the answer request is unanswered, followed by a response to the dead host and an open gate before resume.
It removes the blanket assertion that a refused answer must leave no reply after every kill.
It distinguishes a saved command result from a result actually hidden by a crash and states the exact reply, execution, completion, and notice rules above.

## Evidence for the change

The complete independent finding is `agent://TriageSideAnswer`; its recorded classification is `later/d-held-answer-classification.md`.
The following raw evidence was also read.

Let `H` be `ev-d-final-held/tester-handled-2/evidence/handled-answer-not-taken`, and `Q` be `codex/handled/answer-not-taken`.

| Evidence | What it establishes |
| --- | --- |
| `H/Q/question-refuses/question-refuses-before-the-notice/records.jsonl:7` | The target message `b9c2fe36-6983-4026-98e4-39aab7d74745` has answer debt with the original body and key `42f988c4-1532-4103-835d-eacd90062132`, without completion. |
| `H/Q/question-refuses/termination.jsonl:2` and `dispatch-gate.jsonl:5-8` | Termination at `1798536447335` precedes refusal at `1798536447336`; the gate then opens and the replacement sends the identical body, receiving `201`. |
| `H/relay.jsonl:62` | Dispatch retains exactly that original reply, ID `a5859ced-eae4-4296-bd66-be64a15a998d`. |
| `H/Q/question-refuses/answers.jsonl:2` | Recovery has `ran:1`, `told:0`, `recorded:1`, and `[originalAnswer]`. |
| `H/Q/question-refuses/final/records.jsonl:9` | The target has a successful `answered-side-question` completion. |
| `H/report.json`, `/results/0/reason` | The sole failure was the old zero-reply assertion in `assertAnswers`, reached from `killedBeforeNotice`. |
| `H/Q/question-may-have-stored/question-may-have-stored-before-the-record/records.jsonl:15` | The fourth-message cut also retains the original answer debt before completion. |
| `H/Q/question-may-have-stored/answers.jsonl:1-5` | The old uncertain-write branch completed its ordinary, held-response, post-record, and pre-record cases with exact counts. |

The immutable fixture's restart kills before its callback and resumes afterward (`host-records-codex-answers.ts:35-40`).
The product saves answer debt before sending, recovers it without another model answer, and retains it until completion (`claude-record-delivery.ts:406-425,613-625,933-944`).
Its command recovery checks answer debt before choosing “result not known” (`claude-record-delivery.ts:1133-1155`).
These facts motivate requiring debt in all three unfinished cuts on Codex and Claude Code and keeping the command distinction on Oh My Pi.
The independent review `agent://ReviewAnswerOracle` identified that the first draft let a missing debt lower the expected reply count and that the fifth message only logged replies.
The adapter declaration now fixes the expectation independently of the observed crash state, and the fifth message now calls the same exact-answer assertion.
The second review `agent://ReviewAnswerOracleV2` identified that a refusal followed by recovery under a new request key could still retain one answer and pass.
The gate now captures the actual request header, `hasSavedAnswer` binds the first request's key to the durable debt, and the saved-answer assertion requires every request to retain that key.
These key checks apply only to hosts declared to save answers; Oh My Pi's fallback is unchanged.
The gate's state-change method and `wire.py` substitution anchors are untouched.
Immutable `delivery.ts:159-178` passes the saved result key to `DispatchClient.deliveryReply`; `dispatch-http.ts:2397-2399,3484-3489,3864-3869` keeps the supplied key and emits it in the HTTP header.

## Unchanged sensitivity and limits

`refusedOnce`, the waiting-answer schedules, all holds, the kill order, redelivery, notice deadlines, and existing notice/execution/completion counters are unchanged.
`killedAfterRecord` still waits for the message's end, kills the conversation writer, restarts, and requires the notice before checking exact counters.
No lost-notice assertion was removed or relaxed.

Control row 4 remains attributed only to its independent `question-may-have-stored` third-message failure.
Let `C` be `ev-d-final-controls/tester-codex-record-before-notice/evidence/handled-answer-not-taken`.
The control mutation replaces awaited notification with a two-second timer (`later/d-controls/patches/record-before-notice.patch:8-9`).
The target completion is at `1798536635465` (`C/Q/question-may-have-stored/final/records.jsonl:12`), `done` follows at `1798536635468` (`C/relay.jsonl:333`), and termination follows at `1798536635532` (`termination.jsonl:3`).
The target has no notice in the saved queue log; its final events show completion without target notice handling (`final/events.jsonl:73-84`).
`C/report.json` and `C/Q/verdict.json` retain the separate 45,000 ms missing-notice failure.
The positive saved third-message sequence instead confirms the notice at `1798536457922` before completion at `1798536457923` (`H/Q/question-may-have-stored/final/events.jsonl:112-115`).
The repaired assertion does not change that branch's boundary or missing-notice check.
A new positive run and matched control are still required; the old evidence is not a new passing result.

The old refusal branch stopped at its second message.
Its later cuts were not exercised, and the saved Codex run exercised no commands.
The shared command rules above follow the immutable saved-debt and recovery code, not a new command execution.

The second cut does **not** prove a kill after a live host decoded refusal or `KEY_COMMITTED` but before it notified the agent.
It kills before the response exists for that process.
Verification v37's `c-handled` asks for a pre-notice kill in refusal and uncertain-write cases; if that means the live-decoded-response boundary, this schedule leaves that coverage gap.
No new product boundary was added and no extra coverage is claimed.
