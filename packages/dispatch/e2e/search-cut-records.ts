import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import type { CutRecord } from "./reading-rows";

/** TestMathSearchHeadlineBoundariesKeepWholeFormulas in api/search_headline_test.go measures
 *  these compact readings from the corpus sources on both grammars. */
const DISPLAY_END_TEXT = `Before anchor $$ \\text{${"filler ".repeat(21).trimEnd()}`;
const DISPLAY_START_TEXT = `${"filler ".repeat(8).trimEnd()}} \\frac{a}{b} $$ anchor${" tail".repeat(12)}`;
const FENCE_SOURCE = `\\text{${"filler ".repeat(30).trimEnd()}} \\sqrt{y}`;
const FENCE_END_ORDINARY = `Before anchor \\text{${"filler ".repeat(20).trimEnd()}`;
const INLINE_END_TEXT = `Before anchor Compare $\\text{${"filler ".repeat(20).trimEnd()}`;
const INLINE_START_TEXT = `${"filler ".repeat(8).trimEnd()}} x^2$ first. anchor${" tail".repeat(12)}`;

export const SEARCH_CUT_RECORDS = [
  [
    "display ends",
    {
      cut: { intact: [], ordinary: DISPLAY_END_TEXT, shows: DISPLAY_END_TEXT },
      text: fixture("math-search-cut-display-end").markdown.trimEnd(),
    },
  ],
  [
    "display starts",
    {
      cut: { intact: [], ordinary: DISPLAY_START_TEXT, shows: DISPLAY_START_TEXT },
      text: fixture("math-search-cut-display-start").markdown.trimEnd(),
    },
  ],
  [
    "fence ends",
    {
      cut: {
        intact: ["math-fence"],
        ordinary: FENCE_END_ORDINARY,
        shows: "Before anchor",
        sources: { "math-fence": [FENCE_SOURCE] },
      },
      text: fixture("math-search-cut-fence-end").markdown.trimEnd(),
    },
  ],
  [
    "fence starts",
    {
      cut: {
        intact: ["math-fence"],
        ordinary: `${FENCE_SOURCE} anchor${" tail".repeat(30)}`,
        shows: `anchor${" tail".repeat(30)}`,
        sources: { "math-fence": [FENCE_SOURCE] },
      },
      text: fixture("math-search-cut-fence-start").markdown.trimEnd(),
    },
  ],
  [
    "inline ends",
    {
      cut: { intact: [], ordinary: INLINE_END_TEXT, shows: INLINE_END_TEXT },
      text: fixture("math-search-cut-inline-end").markdown.trimEnd(),
    },
  ],
  [
    "inline starts",
    {
      cut: { intact: [], ordinary: INLINE_START_TEXT, shows: INLINE_START_TEXT },
      text: fixture("math-search-cut-inline-start").markdown.trimEnd(),
    },
  ],
] as const satisfies readonly (readonly [string, CutRecord])[];
