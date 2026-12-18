# How soon Rewrite and Define show their words in production

`e2e/acceptance/model-aid-timing.sh` reads in production how soon Rewrite and Define showed people their words, by build, for each aid a file of `e2e/acceptance/model-aid-timing.d/` names (`<aid>.env`: the aid's value in the page's RUM action and in the server's run record, the run record's outcome of a run whose words were stored, and how many shown presses make an after window ready, 10 for Rewrite and 5 for Define).
Its mode `visible` reads the page's RUM action `dispatch.model-aid` with `pup rum events` in the RUM environment `RUM_ENV`, split by its `web_build`; its mode `server` reads the run records, the lines `msg="dispatch: model aid run"` of Dispatch's container logs, with `gcloud logging read` in `LOGGING_PROJECT`, split by their `build`.
`AFTER_BUILD` names the after window's builds and `BEFORE_BUILD` the before window's, each one build or several split by commas, and `BEFORE_BUILD` may be `none`; each read covers the last `DAYS` days (30 unless set), and `AID` reads one aid alone.
For each aid and window it prints one line with the count of each outcome, the failed share and the p50 and p90 of each time, a p90 being the value at rank ceil(0.9 n), the largest where there are fewer than 10 values, and the line says so; a failed or abandoned press enters no time.
It exits 0 when every after window it read is ready, 3 when one is not, with when to read again, and 2 with `UNKNOWN` and what it could not read when an input is unset, a read fails or the RUM answer is cut short.
From the repository root:

```bash
RUM_ENV=<RUM environment> AFTER_BUILD=<entry chunk path> BEFORE_BUILD=none AID=rewrite \
  bash packages/dispatch/e2e/acceptance/model-aid-timing.sh visible
LOGGING_PROJECT=<project> AFTER_BUILD=<server commit> BEFORE_BUILD=none AID=rewrite \
  bash packages/dispatch/e2e/acceptance/model-aid-timing.sh server
```

`FIXTURE`, where set, names a directory of saved answers it reads in place of the network; `cd packages/dispatch && bun test e2e/__tests__/model-aid-timing.test.ts` runs it over the five of `e2e/acceptance/model-aid-timing.fixture/`, whose figures are worked out by hand.
