import { expect } from "@playwright/test";

export interface NoneOf<T> {
  readonly amongAtLeast: number;
  readonly are: (item: T) => boolean;
  readonly measured: string;
  readonly matched: string;
}

export function expectNoneOf<T>(items: readonly T[], clause: NoneOf<T>): void {
  const { amongAtLeast, are, matched, measured } = clause;
  if (amongAtLeast < 1) {
    throw new Error(
      `expectNoneOf over ${measured} asks for at least ${amongAtLeast} of them, which is the ` +
        "empty measurement this helper exists to refuse: name the count the clause needs."
    );
  }
  expect(
    items.length,
    `only ${items.length} ${measured} were measured, under the ${amongAtLeast} this clause ` +
      `needs: "no ${matched}" is met by an empty set rather than by the page doing its job`
  ).toBeGreaterThanOrEqual(amongAtLeast);
  const matches = items.filter((item) => are(item));
  expect(matches, `${matches.length} of ${items.length} ${measured}: ${matched}`).toEqual([]);
}
