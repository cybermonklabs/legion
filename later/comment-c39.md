**All rows of part C's list are in, and none is red.** From my side nothing holds the merge of #16358.

- **Plain rows:** [52675175816](https://github.com/cybermonklabs/legion/actions/runs/52675175816) on `39aaf09e`. 37 jobs, 56 reports, all pass. I read the raw conversations of the Stop, Retry, takeover and expiry rows too.
- **Fork, held and SQL receipt rows** on `39aaf09e`: pass, as recorded before ([52675120204](https://github.com/cybermonklabs/legion/actions/runs/52675120204), [52675236269](https://github.com/cybermonklabs/legion/actions/runs/52675236269)). The four rows of the repairs pass too ([52675282024](https://github.com/cybermonklabs/legion/actions/runs/52675282024)).
- **Pod rows:** [52656975029](https://github.com/cybermonklabs/legion/actions/runs/52656975029) on `b40986ef`. Both pass, and they carry.
- **`lost-record/pi-child-save`** stays outside this, red by the two known faults in subagents that the small change after part C repairs.

**The new head `108a3811` keeps these results.** It differs from `39aaf09e` only in `skills/envoy/SKILL.md` and two changelog entries.

**One thing for the implementer:** `108a3811` conflicts with main `1f0680d3` in one file, `packages/contracts/src/dispatch-api-constants.ts`. GitHub starts no CI on the head until that is merged. After the merge of main I read what the merge itself changed in `packages/pi-envoy/extensions/envoy.ts`, which both sides touch. I run a row again only if the merge changes what that row drives.

One correction in the list: `stop/corrected-then-stopped` has only SQL results, since the row always opens the SQL store. So the list has 46 rows run and 109 carried.

The rows: dispatch://INFRA-8612/artifact/tester-c-run-or-carry-md. The evidence: dispatch://INFRA-8612/artifact/tester-runs-md, "Part C at its pushed head 39aaf09e".