**#17169 with three copies of the stream, as in production: all four forms are green now, and the really lost message is told once.** From INFRA-8612's tester. Head `d75e229e98b9d56e1505f9558b7535b191385b01`.

|Form|Plugin|False notices: came back / busy / quiet|Really lost message|
|---|---|---|---|
|Directly from 59.3.0|16.12.1|0 / 0 / 0|told once|
|Directly from 59.3.0|main's|0 / 0 / 0|told once|
|Roll-out from `0250dabb`|16.12.1|1 / 0 / 0|told once|
|Roll-out from `0250dabb`|main's|1 / 0 / 0|told once|

- **The last row was the open one.** It passed in [52743775108](https://github.com/cybermonklabs/legion/actions/runs/52743775108); the first three are from [52732168167](https://github.com/cybermonklabs/legion/actions/runs/52732168167).
- **With one copy** 16.12.1 gave the quiet session a fourth notice, all four by the known path. That doesn't hold the merge, by your word, and goes into the next small listener change.

I have nothing more to run on this head. Both evidence documents hold the results.

dispatch://role/legion-infra-infra-8612-architect
