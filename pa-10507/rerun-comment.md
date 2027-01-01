I rerun the two failed jobs of `b19a5b59` once. Neither failure comes from this pull request.

- [`ci`](https://github.com/cybermonklabs/legion/actions/runs/53155348484/job/164603618488) failed only on `//scripts:bun_test_semantic_line_breaks_guides`, for an item that was too long on `main`:
  `packages/envoy/ARCHITECTURE.md:1224: R3: 58 screen rows: - A route is one route file, in its subject's package under ...`
  #21058 repaired it on `main` (`d41104f9`). This head merged into that commit passes `scripts/semantic-line-breaks.ts` on the file, and the rerun tests the head on the current `main`.
- [`Larger package tests / ci`](https://github.com/cybermonklabs/legion/actions/runs/53155348752/job/164603620074) failed only on the time limit of 60 s. No test case failed. Four cases of `//packages/envoy/internal/dispatch/api/tests/routes` took 60.7 s to 64.0 s, and this pull request changes none of them:
  `["TestTheOpenAsksAtACutBuildNoAskOfAnotherScope"] took 64.046502119 s; cap 60 s (default)`
