import { expect, test } from "bun:test";

import { carriesEveryLabel, labelKey } from "./label-match";

const LABEL_PAIRS: readonly (readonly [string, string, boolean])[] = [
  ["Frontend", "FRONTEND", true],
  ["frontend", "Frontend", true],
  ["backend", "frontend", false],
  ["front end", "frontend", false],
  ["\u017f", "s", true],
  ["\u039f\u0394\u039f\u03a3", "\u03bf\u03b4\u03bf\u03c2", true],
  ["\u039f\u0394\u039f\u03a3", "\u03bf\u03b4\u03bf\u03c3", true],
  ["\u00b5", "\u03bc", true],
  ["\u212a", "k", true],
  ["\u212b", "\u00e5", true],
  ["\u1e9e", "\u00df", true],
  ["\u00df", "ss", false],
  ["\u0130", "i", false],
  ["\u0131", "I", false],
  ["\u0131", "i", false],
  ["\u1fd3", "\u0390", true],
  ["\ufb05", "\ufb06", true],
  ["\u01c5", "\u01c6", true],
  ["\u13a0", "\uab70", true],
];

test.each(LABEL_PAIRS)(
  "%p and %p are one label exactly where the server's labelfold holds them so: %p",
  (left, right, same) => {
    expect(labelKey(left) === labelKey(right)).toBe(same);
    expect(carriesEveryLabel([right], [left])).toBe(same);
  }
);
