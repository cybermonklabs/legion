import { afterEach, beforeAll, expect, test } from "bun:test";
import { cleanup, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { BeforeEffects, stepBeforeEffects } from "../../__tests__/before-effects";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import {
  READING_MATH_TEXT,
  READING_MATH_TEXT_TREE,
  READING_MATH_TREE,
} from "../../__tests__/reading-math";
import { warmMarkdownRenderer } from "./markdown-engine";
import { RefRowLabel } from "./RefPickerList";
import type { RefPickerRow } from "./ref-picker";

beforeAll(warmMarkdownRenderer);
afterEach(cleanup);

// A block's row, as `blockRows` makes it from a `part_of` excerpt that holds the math fixture's
// text: its label is the text as written on one line, which the row draws until the reader's
// engine answers, and then the projection of the tree the server read the excerpt into. In the
// commit that mounts the row, before its effects, the row shows the label, dollars and fences
// included; once the projection answers, each formula of a stored tree reads as its source.
test("ref-picker-row-label: a block's row shows its label as written until the engine answers, then each formula's source among its words", async () => {
  for (const [tree, words] of [
    [
      READING_MATH_TREE,
      "Compare x^2 first. \\frac{a}{b} \\begin{equation}x=y\\end{equation} \\sqrt{y}",
    ],
    [
      READING_MATH_TEXT_TREE,
      "Compare $x^2$ first. $$ \\frac{a}{b} $$ $$ \\begin{equation}x=y\\end{equation} $$ \\sqrt{y}",
    ],
  ] as const) {
    const row: RefPickerRow = {
      detail: "CORE-1",
      id: "ref-picker-block-block-1",
      kind: "comment-block",
      label: READING_MATH_TEXT.replace(/\s+/gu, " ").trim(),
      prose: { markdown: READING_MATH_TEXT, source: undefined, tree },
      reference: "dispatch://CORE-1/comment/comment-1#b-block-1",
    };
    const drawn: (string | null)[] = [];
    const { beforeEffects, step } = stepBeforeEffects();
    beforeEffects(() => drawn.push(screen.getByTestId("row-label").textContent));
    const view = render(
      <MemoryRouter>
        <div data-testid="row-label">
          <RefRowLabel row={row} />
        </div>
        <BeforeEffects step={step} />
      </MemoryRouter>
    );
    try {
      expect(await screen.findByText(words)).toBeDefined();
      expect(screen.getByTestId("row-label").textContent).toBe(words);
      expect(drawn).toEqual([
        "Compare $x^2$ first. $$ \\frac{a}{b} $$ $$ \\begin{equation}x=y\\end{equation} $$ ```math \\sqrt{y} ```",
      ]);
    } finally {
      view.unmount();
    }
  }
});
