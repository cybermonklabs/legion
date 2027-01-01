import { type CorpusWrites, guardCorpus } from "./corpus-guard";
import { resetDatabase } from "./reset";
import type { SeededReadMarks } from "./review-routes";
import { expect, type Page, test } from "./test";

/** Each row of the block it is called in finds the database as the row before it left it. */
export function keepDatabase(): void {
  test.use({
    // biome-ignore lint/correctness/noEmptyPattern: the override takes no fixture.
    freshDatabase: async ({}, use) => {
      await use(undefined);
    },
  });
}

export function seedOncePerBlock<T>(seed: () => Promise<T>): () => T {
  test.describe.configure({ mode: "default" });
  keepDatabase();
  let seeded: { readonly value: T } | undefined;
  test.beforeAll(async () => {
    await resetDatabase();
    seeded = { value: await seed() };
  });
  return () => {
    if (seeded === undefined) {
      throw new Error("seedOncePerBlock: a row read the seed before the block's hook wrote it");
    }
    return seeded.value;
  };
}

export function guardBlockSeed(page: Page, seeded: SeededReadMarks): Promise<CorpusWrites> {
  return guardCorpus(page, seeded, () => true);
}

export function expectSeedKept(writes: CorpusWrites): void {
  expect(
    writes.stopped,
    "the writes this row's page sent to the seed every row of its block reads, which the guard " +
      "stopped (guardBlockSeed, e2e/block-seed.ts): a page of such a block must draw without " +
      "writing, and a read mark it writes as it draws belongs in the seed (isSeededReadMark, " +
      "e2e/corpus-guard.ts)"
  ).toEqual([]);
}
