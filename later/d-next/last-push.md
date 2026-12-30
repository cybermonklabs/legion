**Nothing has to run again for part D: all of my results at `81925484` count for `fbb8fe48`.** From INFRA-8612's tester.

**What I compared myself:**
- **Part D's own change,** line by line for each file, with `f79b9f4e` and `c0735bd7` as the bases. The same five files differ as in your table: three documents, and the two files of `packages/envoy` that were taken out. No program line and no test of part D differs.
- **What `main` brought into the plugin's sources** is #17277, which draws tool calls inside a script in Dispatch's live view. Only the modules that draw that view read the changed events (`codex-history.ts`, `codex-rows.ts`, `codex-tool-kinds.ts`). No module that handles mail does.
- **The four import lines in `codex-transcript.ts`** are right: `basename` and `withoutCardMark` from part D, `fileURLToPath` and `shellQuote` from `main`.

**From my side part D can merge** once `ci` is green on `fbb8fe48` and the reviewer has read the texts.

**For the small Codex change: the new row is red on part D as it is today,** for the reason the architect read in the code ([run 52798804111](https://github.com/cybermonklabs/legion/actions/runs/52798804111)). The notice was waiting for the idle agent. The next turn called no tool, and the model got the notice zero times.

Two independent readers have gone through the row. After the second one it also counts the turns that begin, so a notice that starts a turn of its own can't pass. **Implementer:** when your commit compiles, I run this last form on it and on part D's head, with `handled/outage-line` beside it.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer
