import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { node } from "./composer-fixture";
import { styleNames } from "./outline-fixtures";
import { TreeRows } from "./TreeRows";
import type { DrawnRow } from "./tree-fold";

/**
 * Where the control that draws the next page of a node's children stands (R15).
 *
 * It is drawn by `TreeRows` with the rows it is given, which is how `IssueTree` draws it: one
 * page row, at the level its node's children stand at. What a row of the outline draws on its
 * face is read a row at a time (`NodeRow.drawn.test.tsx`), and which rows there are, the page
 * row among them, in `tree-fold.test.ts`.
 */

/** The node whose children the control pages: it draws no row of its own here. */
const PAGED = node({ id: "statement-1", type: "comment" });

/** The rows as `IssueTree` hands them to `TreeRows`: the control that pages `PAGED`'s children,
 *  at the level those children stand at. */
function pageRow(level: number): readonly DrawnRow[] {
  return [{ kind: "page", left: 7, level, of: PAGED, trail: [] }];
}

/** The control drawn at `level`, with a redraw at another level, as a move of its node draws it
 *  again at its children's new depth. */
function renderPageControl(level: number) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const drawn = (rows: readonly DrawnRow[]) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <TreeRows
          artifacts={new Map()}
          context={new Set()}
          editing={undefined}
          focused={undefined}
          isClosed={false}
          onFocus={() => {}}
          onPage={() => {}}
          onToggle={() => {}}
          points={new Map()}
          rows={rows}
          tabStop={undefined}
          threads={new Map()}
          unplaced={undefined}
        />
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(drawn(pageRow(level)));
  return Object.assign(view, {
    atLevel: (at: number) => {
      view.rerender(drawn(pageRow(at)));
    },
  });
}

// R15 and the frame a move draws: the control stands at the level of the rows it draws, its
// words where their words stand, and it holds that level in its own padding. A custom property
// is inherited, so a level held in one on the control reached every element inside it, and a
// move changes the level of every row of the subtree it moves, the row that pages a node's
// children among them.
test("the control that draws more of the outline holds its level in its own padding", () => {
  const view = renderPageControl(3);
  try {
    const control = view.container.querySelector<HTMLElement>("[data-tree-page]");
    if (control === null) throw new Error("the rows draw no [data-tree-page]");
    expect(styleNames(control), "the control sets something the elements inside it read").toEqual([
      "padding-left",
    ]);
    expect(control.style.paddingLeft).toBe("calc(var(--row-indent) * 2 + var(--row-words))");
    view.atLevel(5);
    expect(styleNames(control), "the control at its new level sets something inside it").toEqual([
      "padding-left",
    ]);
    expect(control.style.paddingLeft).toBe("calc(var(--row-indent) * 4 + var(--row-words))");
    // The guides it draws down the levels above it hold their own level, and each draws nothing
    // inside itself, so nothing inherits one.
    for (const inside of control.querySelectorAll<HTMLElement>("*")) {
      const own = styleNames(inside).filter((name) => name.startsWith("--"));
      if (own.length === 0) continue;
      expect(
        own,
        "an element inside the control holds a custom property other than a guide's level"
      ).toEqual(["--guide"]);
      expect(
        inside.childElementCount,
        "the guide holding that level draws elements inside it"
      ).toBe(0);
    }
  } finally {
    view.unmount();
  }
});
