# Released-host additional listener cases

## Reading plan

Exploratory finite-run comparison of candidate run 52500937265 with base run 52501010522. Both workflow success notices and the candidate's five PASS lines were seen before this plan. Read every early-return.jsonl in both complete downloaded arms; compare conversation counts and each uncollapsed delivery/answer array against the closed expected table, not just workflow status. No sampled rate or general performance inference is estimated.

Required conversation counts, ordered seenPost / seenDirect when present / missedPost / missedDirect: synthetic resume-only posts-only is 1 / absent / 0 / 1 on base and 1 / absent / 1 / 1 on candidate; synthetic resume-only after a direct is 1 / 1 / 1 / 1 on both; actual deleted replay file is 1 / 2 / 0 / 1 on both Claude Code and Codex. Every delivered copy needs received then done. Candidate-only extra conversation effects fail. Confirm the loss premise, old/new record state, consumer start, listener source and released plugin pin from the files. No host or workflow is rerun for this reading.

## Observed results

All eight subcases per arm matched their expected counts in `early-return.jsonl`. Each arm has five complete scenario reports, with no `notRun` entries. Both listeners use released plugin `442ad5d6019c02793e527c4b37e4e3efaafeb2f0`; the scenarios select it with `base: true`. The candidate fixture reports source `c18f496a2067db02dcb29fd8bfb314bf5a0edabb`; the base fixture reports `9f2a0fcca8d9f809ca3627dfd8427070b1c93a7c`.

Conversation counts below are T1 / D0 / P / D1; `–` means the schedule sent no D0.

| Host and subcase | Base | Candidate | Base consumer starts | Candidate consumer starts |
| --- | --- | --- | --- | --- |
| Oh My Pi, synthetic resume-only, posts only | 1 / – / 0 / 1 | 1 / – / 1 / 1 | 5 | 1 |
| Oh My Pi, synthetic resume-only, after a direct | 1 / 1 / 1 / 1 | 1 / 1 / 1 / 1 | 8 | 1 |
| Claude Code, synthetic resume-only, posts only | 1 / – / 0 / 1 | 1 / – / 1 / 1 | 5 | 1 |
| Claude Code, synthetic resume-only, after a direct | 1 / 1 / 1 / 1 | 1 / 1 / 1 / 1 | 10 | 1 |
| Codex, synthetic resume-only, posts only | 1 / – / 0 / 1 | 1 / – / 1 / 1 | 5 | 1 |
| Codex, synthetic resume-only, after a direct | 1 / 1 / 1 / 1 | 1 / 1 / 1 / 1 | 9 | 1 |
| Claude Code, actual missing replay file | 1 / 2 / 0 / 1 | 1 / 2 / 0 / 1 | 4 | 1 |
| Codex, actual missing replay file | 1 / 2 / 0 / 1 | 1 / 2 / 0 / 1 | 4 | 1 |

Each returned wire copy has exactly `["received", "done"]` in the uncollapsed copy array. The candidate also sends T1 again, but no host shows another T1 line. No subcase shows a gap notice. Before return, each session has no consumer or resume record, its listener row still follows the topic and is not stopped. Synthetic loss retains the handled records and follows but removes only `resume`; actual record deletion has `hasRecord: false`. Every candidate listener binary hash starts `dada10d655cc`; every base hash starts `fe720483dbe8`.

The missing-file case does not show recovery of P: both released plugins confirm P unseen and show D0 twice. The narrow comparison finds no candidate-only additional conversation effect. This is not a pass for final C, D or E, or proof that released plugins recover a deleted replay file.

Candidate run: https://github.com/cybermonklabs/legion/actions/runs/52500937265

Base run: https://github.com/cybermonklabs/legion/actions/runs/52501010522

Independent cross-check is pending; no broader verdict is recorded.
