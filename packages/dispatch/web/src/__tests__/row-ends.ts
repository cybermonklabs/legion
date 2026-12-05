import { afterEach, test as bunTest } from "bun:test";

/** A step a row runs at the end of its own body (`rowsWithEnds`). */
type RowEnd = () => Promise<void>;

/** The `test` of `rowsWithEnds`: a row, and `test.each`'s rows, each ending with the steps left
 *  for it. */
type EndingTest = ((label: string, body: () => Promise<void>) => void) & {
  readonly each: typeof bunTest.each;
};

/**
 * The `test` of a file whose fixtures leave a step for the end of each row that draws a page, and
 * `end`, which leaves one. Each row, `test.each`'s too, runs the steps left for it at the end of
 * its own body, in the order they were left, so a wait every row needs is written once, where the
 * fixture draws the page, rather than by hand in each row. A step that must end inside the row
 * goes here, not in an `afterEach`, which comes too late: Bun gives the event loop a turn between
 * a row's body and its `afterEach`, and a page's work that ends in that turn sets the page's state
 * outside act, which fails the row (`act-warnings.ts`). A row whose body throws runs none of them,
 * and they are dropped after it. Call it once, at the file's module scope, where the `afterEach`
 * that drops them registers.
 */
export function rowsWithEnds(): {
  readonly test: EndingTest;
  readonly end: (step: RowEnd) => void;
} {
  const ends: RowEnd[] = [];
  afterEach(() => {
    ends.length = 0;
  });
  const ending =
    <Args extends unknown[]>(body: (...args: Args) => unknown) =>
    async (...args: Args) => {
      await body(...args);
      for (const step of ends.splice(0)) await step();
    };
  const row = (label: string, body: () => Promise<void>) => bunTest(label, ending(body));
  const each = ((table: unknown[]) => (label: string, body: (...args: unknown[]) => unknown) =>
    bunTest.each(table)(label, ending(body))) as unknown as typeof bunTest.each;
  return {
    test: Object.assign(row, { each }),
    end: (step) => {
      ends.push(step);
    },
  };
}
