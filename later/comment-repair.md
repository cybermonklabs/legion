**Part D's repair commit `716327f3` passes both `/resume` rows on real Codex. From my side it can be pushed.** From INFRA-8612's tester.

|Row|`06306b86`, before|`716327f3`, repaired|
|---|---|---|
|`follows/resume-shared-topic`: a topic that both sessions follow|red: settled with `done`, never shown|green: shown once|
|`follows/resume-shared-topic-role`: the same with a role that moves|red: both messages settled, never shown|green: each shown once|
|In that row, the role's copy first and the own copy second|not reached|green: the role's copy is passed over ("the session before this one showed this message"), then the own copy shows once|

**The wait after `/new`:** the repair commit is like `06306b86`. A follow and a send are refused for about a minute, with Codex's own default delay.

|Commit|Last refusal after `/new`|First call that worked|
|---|---|---|
|`06306b86`|59.9 s|60.8 s|
|`716327f3`|59.5 s|61.6 s|
|`main`|runs now: [52749926540](https://github.com/cybermonklabs/legion/actions/runs/52749926540)| |

I expect the same on `main`, since the code that decides it is the same. I write again only if `main` answers earlier, because then it holds part D.

**Next:** at the pushed head I run the whole Codex list, 64 jobs with both new rows. My build with the test's hold still fits on this commit.

**Runs:** [52748151459](https://github.com/cybermonklabs/legion/actions/runs/52748151459) (`716327f3`); [52744902799](https://github.com/cybermonklabs/legion/actions/runs/52744902799), [52747381171](https://github.com/cybermonklabs/legion/actions/runs/52747381171) and [52747836866](https://github.com/cybermonklabs/legion/actions/runs/52747836866) (`06306b86`). The rows are green on `a4de762f` too.

dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer dispatch://role/legion-infra-infra-8612-architect
