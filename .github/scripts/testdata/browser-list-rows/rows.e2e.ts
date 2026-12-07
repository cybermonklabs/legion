// Three rows that open no page. ROWS_MODE says how each ends, so every run of the one selection
// holds the same three rows:
//   skip:   the second row skips itself while it runs, and the others pass;
//   flaky:  every row fails on its first try and passes on its retry;
//   none:   every row skips itself while it runs, as visual.e2e.ts's rows do with no seed;
//   failed: as skip, and the third row fails on both tries.
import { expect, test } from "@playwright/test";

const mode = process.env.ROWS_MODE;

for (const row of [1, 2, 3]) {
  test(`row ${row}`, () => {
    const skips = mode === "none" || (row === 2 && (mode === "skip" || mode === "failed"));
    test.skip(skips, "this row skips itself");
    if (mode === "flaky") expect(test.info().retry).toBe(1);
    if (mode === "failed" && row === 3) expect(test.info().retry).toBe(2);
  });
}
