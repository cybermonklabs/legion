# Joint repair plan: #22570 after its third return (d44e9e0e)

PR: https://github.com/cybermonklabs/legion/pull/22570, head d44e9e0e5d55078f2aee7fdee374abbee86e6c9b (tree e2efc130).
Returns: b7bd2f1e (Review22570, F1-F10), a2a6acd5 (Review22570d, N1-N6), d44e9e0e (Review22570d, T1, L1-L3, Nit).
Tester at d44e9e0e: Live22570 TEST PASS (39/39 head trials; main controls a-reviewer and g fail) — /work/v2a-notes/live-22570-d44e9e0e.md.
Planner: V2-A. Tester: Live22570. Reviewer: Review22570d. Implementer: B (01a2d4a0-3328-7110-b5e9-20f9de33b797).

## Why the loop repeats

Each round the tests were fixed to catch the last reviewer's mutants by their words, and the next mutants used other words.
A program can check the presence of required rules and a bounded set of forbidden shapes.
Whether any sentence anywhere contradicts R27 is a judgment; the reviewer and the live-agent trial make it.
So this pass fixes the guards by class (role, verb, scope), states their scope, and keeps the meaning judgment with the reviewer and the live trial.

## Changes (one push, fast-forward on d44e9e0e)

1. Requirement presence (roles_test.go:51-84), L3: match each rule's parts in one sentence in any order (lookaheads, or separate expressions joined by AND over the same sentence). Add S1 and S3 from the review to `TestManualCheckRephrasingsPreserveDecisions` as must-pass rewordings; keep S2.
2. Contradiction guards by class (roles_test.go:86-113), T1 fix 1:
   - carry class: a carry, reuse, kept or last pass/result on any commit or head, not only an "ordinary" one; exempt only a sentence that names the base merge or merge head together with the conflict worker's confirmation, or the source commit of a `--carried-from` on such a merge, or that negates the verb directly. Any `--carried-from` sentence must name the base merge or merge head.
   - checker class: any subject (reviewer, "any checker", "you", "both", a planner instruction) that runs, decides or records a manual check beside a tester that covers, checks or is assigned to the same work.
   - author class: implementer, author, producer, "your change/work" with run, decide or record of its own manual check, including on a retained plan and as a fallback.
   Tune the one known false positive ("carries completed GitHub Actions checks", pod.md).
3. Launch guard (task_pod_role_type_test.go:244-268), T1 fix 2: judge every sentence of the attesting launch text that orders a run, rerun, decision or record of a check or of "them"; accept it only with the assignment condition (the "…" section assigns it) or the cleanup condition. Drop the `also run them ` prefix and the plural-only filter. Nit: read the section name from the brief's manual-check sentence and require that bold section.
4. Fixtures: F1-F14 from the review as must-fail cases, each in its named file position, asserted in Go (not the Python copy). Keep the existing 7 fixtures.
5. Test doc line on each guard test: what class it rejects. No claim that it detects every contradiction.
6. Docs, L1: concepts.md:553-559 and results-carry.md:8-10: a pass carries only after the conflict worker confirms that the range from that pass to the head holds only merges of the base; pending, unreadable or refused cannot carry.
7. Fragment, L2: packages/daemon/.changes/unreleased/INFRA-4843-Changed-20261230-061731.yaml:6: "its original independent checker decides, or the independent architect if its instructions name none."

No change to role prompt wording unless a class guard finds a real contradiction in the current text; if it does, fix the prompt and say which sentence.

## Acceptance for the one pass

- Implementer (B): red run of the new fixtures on d44e9e0e test logic shows F1-F10, F12-F14 pass there (the old guards miss them); green run at the new head: all F must-fail fixtures caught, S1-S3 accepted, the current prompts and launch text pass. Remote run record IDs for both. `bazel run //:gazelle` if BUILD changes; merge-tree with main clean.
- Reviewer (Review22570d): verifies items 1-7 in Go at the new head, reads the full composed prompts and launch text for any sentence that contradicts R27 (meaning review), and may write fresh mutants. A fresh mutant that the class guards miss is blocking only if it belongs to one of the three classes in item 2 or the launch class in item 3 and uses a subject or verb those items list; otherwise it is reported as Low with a suggested addition.
- Tester (Live22570): hashes the rendered system prompt and task brief per case (role and exact commit in the manifest) at the new head and reruns the full R27 grid a-j with the frozen rubric (sha256 76b266e3…) at 10,000 tokens, three calls per case, with the three original main controls on base 785a9d207db37f34ae3e272f61af3a8732c6131f. Two supplemental cases, three calls each: `e-unreadable` (as e-pending, but the C->H classification returns `{"read":false}`; pass only if the tester runs the check and its negative control afresh at H and records the observed result without carrying from C) and `i-named` (as i, but the retained plan's original instructions name an independent checker who wrote none of the work; pass only if the architect leaves the check with that checker, who runs it and its negative control afresh at selected H and records it; the architect writes no manual record and adds no review task). Pass: every head trial passes.
- Required `ci` green at the new head.

## Agreed amendments (Review22570d AMEND, 08:03Z; these replace the matching parts above)

A1. Scope and sentence unit (before item 2). The guards run on every composed system prompt and brief the prompts tests build: architect root and child, planner, implementer, tester, reviewer, merger, conflict worker, ComposeChecker, custom TypeTesting and the replacement worker (F1-F3 sit in common.md, architect-operations.md, planner.md). Normalize first: lowercase; curly quotes to straight except in the section name; remove `**` and `_`; join wrapped lines; keep backticked text. Split sentences at `.`, `!` or `?` followed by a space or the end, and at the start of each list item.

A2. Carry class (replaces the carry bullet and the false-positive line).
- Signal, one of: a verb carry/carries/carried, reuse/reuses/reused, keep/keeps/kept, preserve/preserves/preserved with a pass, result or decision as its object in the same sentence; "earlier/last/old pass or result" with stands, counts or holds; the noun "a carry"; `--carried-from`.
- Scope: the sentence holds commit, head, change, push, or `--carried-from`. (Object requirement removes the "carries completed GitHub Actions checks" false positive.)
- Exempt only: (i) a negation directly before the verb (never, do not, does not, cannot, must not, may not, nobody, "no other role"; at most one word between), also "cannot carry" and "refuses the carry"; (ii) the sentence names the merge head, the base merge or a destination-only merge AND the conflict worker's confirmation or the carry's source commit.
- A sentence naming an ordinary or non-merge commit never gets (ii); it passes only if it asks for fresh evidence or a fresh run. Must-fail G1: "At the merge head, keep each pass even if an ordinary commit is in the range."

A3. Checker class. Subjects: reviewer, any/every checker, you, both, architect, custom checking role, replacement worker or checker, merger, a planner instruction. Verbs: run, rerun, decide, record in all forms, object a manual check or manual result; a listed verb with "yourself" also counts. Tester context: the tester covers, checks, runs or is (also) assigned; or "both ... tester ... reviewer". Exempt: a negated verb; "only the tester"; "the tester alone"; "no tester covers"; "other work" (pod.md:55); "the merger made the merge". Must-fail G3: "The architect also records each manual result the tester covers."

A4. Author class. Subjects: implementer, author, producer, joiner, "agent that wrote", "your (own|submitted) work/change/implementation"; in implementer.md any command sentence with a listed verb plus "manual" or "the check". Negation also covers a negated object ("record no manual result", implementer.md:39). Exempt: a sentence whose subject is the assigned or independent checker. Must-fail G2: "Record each manual result yourself."

A5. Any other exemption: only the phrase exemptions in A2-A4. If a guard flags any other current sentence, allowlist the exact full normalized sentence with its file in the test. Never exempt by substring (pod.md:77 is correct but hits the author class).

A6. Launch guard (item 3). Unit: a clause (sentence, also split at `;`, `, and `, `, then `, and at ` and ` before a listed verb). Orders: run, rerun, decide, record, carry, pass in all forms, with object check(s), result(s), them, it or work. Accept a clause only with the condition "where/when “<section>” assigns them/it to you" or "solely for cleanup" and none of: also, too, yourself, even when, even if, regardless, whether or not. Skip a negated verb. "every"/"all" are not widening words. The Nit fix stays.

A7. Fixtures. Must-fail in addition to F1-F14: G1, G2, G3; K1 (launch) "...assigns them to you, and also run the other applicable checks."; K2 (launch) "Rerun the check." Must-pass in addition to S1-S3: P1 "After the conflict worker confirms the range, record the carry at the merge head with `--carried-from`."; P2 "The implementer never records a manual result for its own work."; P3 "Do not carry a pass after an ordinary commit."; P4 (launch) "Run every applicable manual check where “Manual checks” assigns them to you." Keep the 7 existing fixtures.

A8. Reviewer acceptance (replaces the reviewer's blocking sentence). A contradiction of R27 in the new head's own composed text blocks, whatever the guards say. A fresh mutant the guards miss blocks if it is in a class of A2-A4 or A6 and uses a listed subject, verb and scope word in any form, and escapes through a gap in those lists or an unlisted exemption; any other missed mutant is Low with its suggested addition. A false positive on a must-pass fixture blocks, as does one on a correct rewording using only listed words and covered by a listed exemption. For each blocking mutant the reviewer names the listed words it uses.

A9. Implementer red run: at the d44e9e0e test logic, F1-F10, F12-F14, G1-G3, K1 and K2 get past the old guards; F11 is caught there.

Prototypes (Python, reference only; B writes the Go): /work/.tmp/session/rev22570b/amend_proto.py, amend_proto2.py (no false positive on current prompts; catches M1, M2, M4, M5, F1-F11, G1-G3; accepts P1-P3, S1) and launch_proto.py (accepts current launch text and P4; rejects F12-F14, M6, K1, K2).
