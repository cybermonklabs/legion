# A model of a page has a check that does not decide as the code does

A test model works out the state that a page must have after each event.
Where it works that out in the same way as the code, both can hold the same mistake, and every sequence of events passes.

- Beside the model, write one or two checks from the words of the requirement alone.
  They use the reads that were sent, the rows that are held and what is drawn, and take nothing from the code or from the model.
  `class Asked` in `packages/dispatch/web/src/features/refs/referenced-by-model-asked-fixture.ts` is such a pair: no list draws more rows than somebody asked for, and no list that waits for rows is left without a read or a Retry.

- Before the first long run, run each of these checks without the model's own checks, on code broken in each way that the check must catch.

- Random sequences can miss such a break, so give each one a named case as well.
