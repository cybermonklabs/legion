## Qualified controls and additional real-host observations

### Four C causal controls

Each arm used driver `8e51eaae08caf69ef70ae0ec566790a68c1e0ba6`, real packed Oh My Pi at the product pin, and exact-head qualification with zero type diagnostics and a `TS2322` type-error control. The controls changed product rules, not the assertions. Every selected arm produced a complete report and no patched lines.

| Control | Run and tested composition | Observed intended failure | Green companion |
| --- | --- | --- | --- |
| One handled list shared across sessions; files and SQL | [52626561725](https://github.com/cybermonklabs/legion/actions/runs/52626561725), `6f8bce62099231f23584415e6731397eb3c417d7` | The second session answered handled but had zero cards, expected one | b409 narrow `follows/two-sessions`, both stores |
| Never-submitted typed input is not retained for Stop; file steer and SQL aside | [52626797760](https://github.com/cybermonklabs/legion/actions/runs/52626797760), `02cea09770d02f256e6109676dac40c9ba3c1ade` | Stop omitted the never-submitted message from its withdrawn list; the returned card escaped, including after restart and replay | b409 narrow matching own-picture Stop histories |
| Unaccepted late slash command runs; files and SQL | [52627029383](https://github.com/cybermonklabs/legion/actions/runs/52627029383), `b2d2e5ef7c0a0764842d1d4e1f914c181d5a4d27` | `The late /compact executed`; counts changed `[1,1]` to `[2,2]` | b409 narrow late-command rows with same driver, including a timely compact that ran once |
| Store-unanswered notice said twice; files | [52627494284](https://github.com/cybermonklabs/legion/actions/runs/52627494284), `99798dbe4a4c21a9e1ad508fe2bb601610d6628c` | Began notice count two, expected one | b409 held `outage/records-silent` file row; the mutation is on the same held product `39c0f763` |

These are the intended red observations, not full-check passes. An independent reader is checking the raw cuts and pair bindings. There is no claim for a control on another host, storage history or missing behavior.

### SQL burst runner retry

The only runner retry, `sql-burst` in attempt 2 of [52618628099](https://github.com/cybermonklabs/legion/actions/runs/52618628099), reached the packed host and passed `handled/burst-admission`, complete, at tested `e2efe8e4c66b9e4aacaf974866f1795c52eb88c4`. No patched lines. The setup failure in attempt 1 remains recorded; its unauthorized image pull was not a product failure. This supplies the held run's one missing schedule report, but does not repair the two old elapsed-time oracle failures.

### Codex loaded-fork resume: qualified pair

The exact-parent pair is [candidate 52621651066](https://github.com/cybermonklabs/legion/actions/runs/52621651066), product `69d9ef35ecc3aa0529586c9cc6156883116324de`, tested `f7eb92fab21ae2c3420f4b4f8a8f53474524bd00`, pass/complete; and [parent 52622131508](https://github.com/cybermonklabs/legion/actions/runs/52622131508), product `08a5e8911ce826f89cd210f707768a08ace357b4`, tested `31c26a9b52deb319f97e8f07b0d95e7a4f27939c`, failed loaded-source registration after 90 seconds. Parentage and unchanged product package trees in both compositions were checked directly in Git. Both use fixture SHA-256 `814808c1f1b968fbb99949260b648c9dbe09e4b48d096eef088221e8b0d13f13`, host helper `2576789c…`, zero type diagnostics and `TS2322`.

Independent reader `ReadLoadedForkPair` confirms that the old thread stayed loaded in the same Codex and plugin processes on both arms. Native logs say that resume overrides were ignored for a loaded thread; sampled startup/reload signs are empty. The candidate re-registered the source after its first prompt, and waiting direct and topic messages showed there once. The parent completed its source prompt, but the handoff still named the fork and the source stayed 404 while the fork answered 200. This rules out a dead listener and a prompt that never reached the source. A hung plugin server is the strongest alternative, but does not explain the unmoved hook handoff. Credit the commit as a whole, not the prompt hook alone: another hook bundle changed too.

No evidence here distinguishes which topic list the source got back: both sessions follow topic B. It proves no role move, `/new`, child's direct mail after the switch, hook approval, restart, pod placement, older Codex version, or other host. A B post already shown in the fork was also shown once in the source when it returned; it was waiting for both. The reader found no contradiction in the summary.

### Whole-old-container Pi fence candidate

[Candidate 52625625528](https://github.com/cybermonklabs/legion/actions/runs/52625625528), product b409, immutable fixture `fa12f68cdaa460b15209f9a8356a6ea1fef8299b`, reports pass/complete with no errors. Both old-pod entrypoints qualified. All 124 qualified driver source hashes match the immutable overlay; the extra Codex hooks hash matches the untouched product. The downloaded ciphertext matched its SHA-256 and decrypted successfully. The thawed old process's first write was refused with `SessionLeaseLostError`, no held write was saved, and the journal stayed at 17,524 bytes. An independent raw reader and paired reclaiming-control result are still needed. This is not yet a qualified pair or a whole `c-lost-record` pass.

### Authority and remaining work

The live spec is still v50. Live Verification v44 has exactly the same returned text and content hash (`609a96b9…`) as retained v42; no check requirement changed. The corrected outage rows now run on a new driver whose only change is the approved elapsed-time oracle and its document. File-repeat, child and D/E fork replay fixture additions remain subject to source review and real-host runs. Private file and disk-backed SQL receipt jobs are launched, with no timing verdict yet.
