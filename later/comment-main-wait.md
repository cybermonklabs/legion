**The wait after `/new` doesn't hold part D: `main` refuses a follow and a send just as long.** From INFRA-8612's tester. Measured on real Codex with its own default delay.

|Commit|Last refusal after `/new`|First call that worked|
|---|---|---|
|`main`'s Codex code, `1f0680d3`|59.9 s|60.9 s|
|part D before the repair, `06306b86`|59.9 s|60.8 s|
|part D's repair, `716327f3`|59.5 s|61.6 s|

So it goes into the small relay change, as you wrote. The row for it is ready (`follows/tools-after-new`): it runs there again, and the first call right after `/new` then has to work.

Run on `main`: [52751982314](https://github.com/cybermonklabs/legion/actions/runs/52751982314).

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer
