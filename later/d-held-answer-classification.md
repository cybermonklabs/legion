# Old D side-answer classification

Run 52489938903 at assembled product 5e701349bd6419d2d8ecf7950faea684a38d6226 has a fixture-oracle failure, not an observed product defect. Independent read: agent://TriageSideAnswer. No rerun was used.

The request was held; the fixture killed the host before responding, refused the dead request, opened Dispatch, then started the replacement. The durable answer debt survived. The replacement sent the identical saved answer once and Dispatch returned 201. The fixture wrongly expected zero replies because its assertAnswers helper considered only the earlier refusal label, not the crash cut and newly open gate.

Evidence: ev-d-final-held/tester-handled-2/evidence/handled-answer-not-taken/codex/handled/answer-not-taken/question-refuses/dispatch-gate.jsonl lines4–8; termination.jsonl line2 is1798536447335, before refusal1798536447336; answers.jsonl line2 is ran1,told0,recorded1,replies[originalAnswer]. Immutable fixture source later/side-answer-source/5e701349/scripts/e2e/lib/host-records-answers.ts lines251–268 reopens gate before checking zero replies at139.

The refuses branch stopped at its second message. Its later post-record and pre-record cuts are unexercised despite report notRun:[]; the may-have-stored branch completed all four Codex cuts.

Control row4 remains qualified only on its independent question-may-have-stored third-message branch. At mutated41bd962bd470693bb53050638da80224403e18c0 the two-second unawaited notice timer allows completion1798536635465 and done1798536635468 before termination1798536635532. Resume never restores the target notice. Its intended45-second missing-notice assertion fails. The question-refuses branch repeats the same invalid zero-reply oracle and does not qualify the control.

Repair the pre-completion crash oracle to exactly[originalAnswer] while preserving one execution, one completion and the correct notice count. Keep zero replies after a known refusal was durably completed. Inspect killedBeforeRecord too: it also reopens the gate and must distinguish a saved answer debt from genuinely unknown command results. This schedule does not prove a kill after the live host decoded a refusal but before it notified; a separate proof boundary is required for that claim.
