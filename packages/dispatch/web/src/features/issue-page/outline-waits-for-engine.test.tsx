import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { Suspense } from "react";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { whoAmIQuery } from "../../api/queries";
import * as markdownEngine from "../refs/markdown-engine";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { parseNodeReference } from "../refs/routes";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { KEY, node, specRef, statement } from "./decisions-filter/decisions-fixtures";
import { chipName } from "./first-line";
import { IssuePage } from "./IssuePage";
import { ENGINE_WAIT_MS } from "./IssueTree";
import type { NodeChip, TreeNode } from "./issue-tree";
import { framesByHand } from "./outline-fixtures";
import {
  forgetEngineRequest,
  pageRequestedEngine,
  requestMarkdownEngine,
} from "./page-engine-load";
import {
  drawOutline,
  idsOf,
  type LayoutByHand,
  layoutByHand,
  outlineRow,
  outlineRows,
  ROW_PX,
  tasksByHand,
} from "./slices-fixtures";

/**
 * The outline's first drawing waits for the Markdown engine as well as for the reads that place
 * its rows (`IssueTree`'s `placed`): until the engine has loaded, or its load has failed, it draws
 * no row. A row drawn before the engine has loaded draws neither its words nor its held chips'
 * names; they land after a painted frame, and the row then moves (R3). Once the engine has
 * loaded, the commit that first draws the rows holds each row's words and each held chip's name.
 * Where its load fails, the rows are drawn at once, each in the literal text a row draws with no
 * engine (`RowText`).
 *
 * The outline waits only on the load the page started as it chose the new page
 * (`requestMarkdownEngine`), so each case starts that load as `IssuePage` does. This file loads the
 * engine, so a load still out, and one that fails, stand in its place through the exports the
 * outline reads the engine by (`loadedEngine`, `warmMarkdownRenderer`, through `useLoadedEngine`),
 * as `NodeRow.drawn.test.tsx` stands one in for a row. happy-dom lays nothing out, so the page is
 * laid out by hand (`layoutByHand`), and the slices and the frames are held by hand, so a case
 * reads the page before any frame.
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** Every stand-in a case made, put back after it. */
let restores: (() => void)[] = [];
let layout: LayoutByHand;
beforeEach(() => {
  layout = layoutByHand({ band: true });
  const tasks = tasksByHand();
  const frames = framesByHand();
  restores = [layout.restore, tasks.restore, frames.restore];
  // Each case starts from a page that has requested nothing (row 5's tree has no page above it).
  forgetEngineRequest();
});
afterEach(() => {
  for (const restore of restores.reverse()) restore();
});

/** The engine's load, started as the page starts it and still out: `loadedEngine` answers no
 *  engine and `warmMarkdownRenderer` waits, until the case lands the load, with the engine this
 *  file loaded, or fails it. A case builds its tree before, since `displayTree` reads the engine
 *  through `loadedEngine`. */
function holdEngine(): { readonly fail: () => Promise<void>; readonly land: () => Promise<void> } {
  const load = Promise.withResolvers<void>();
  const loaded = spyOn(markdownEngine, "loadedEngine").mockReturnValue(undefined);
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer").mockReturnValue(load.promise);
  restores.push(() => {
    loaded.mockRestore();
    warm.mockRestore();
  });
  requestMarkdownEngine(true);
  return {
    fail: () =>
      act(async () => {
        load.reject(new Error("the engine's chunk did not load"));
      }),
    land: () =>
      act(async () => {
        loaded.mockRestore();
        load.resolve();
      }),
  };
}

/** What a comment of these cases says, in Markdown: its id in bold. */
function commentText(id: string): string {
  return `The comment **${id}**.`;
}

/** The words of the statement `c29` ties, which its chip is named by. */
const STATEMENT_WORDS = "The page draws its rows where they stay, whatever the size of the issue.";

/** Forty comments, `c00` to `c39`, each with the reading the server sends of its words where
 *  `read`, else none, as a server of the build before sends; where `chip`, `c29` ties a statement
 *  the tree holds the words of, whose chip the names read has not named, which stands under the
 *  issue after the comments. */
function issueOf({ chip, read }: { readonly chip: boolean; readonly read: boolean }): TreeNode {
  const tie: NodeChip = { answered: false, gone: false, ref: specRef("r1") };
  return node({
    children: [
      ...idsOf(40).map((id) =>
        node({
          ...(chip && id === "c29" ? { chips: [tie] } : {}),
          id,
          text: commentText(id),
          ...(read ? { tree: displayTree(commentText(id)) } : {}),
          type: "comment",
        })
      ),
      ...(chip
        ? [statement("r1", { text: STATEMENT_WORDS, tree: displayTree(STATEMENT_WORDS) })]
        : []),
    ],
    id: KEY,
    type: "issue",
  });
}

/** Each comment row drawn in the outline, by its node id, with the words it draws: its words'
 *  text, the chips' trail drawn at their end apart. */
function commentRowsNow(): Record<string, string> {
  const rows = [...document.querySelectorAll<HTMLElement>('[role="tree"] [data-node-row]')];
  return Object.fromEntries(
    rows
      .filter((row) => row.dataset.nodeId?.startsWith("c") === true)
      .map((row) => [
        row.dataset.nodeId ?? "",
        [...(row.querySelector("[data-node-words]")?.childNodes ?? [])]
          .filter((child) => !(child instanceof Element && child.matches("[data-node-trail]")))
          .map((child) => child.textContent)
          .join(""),
      ])
  );
}

// Once the reads that place the rows have answered, the outline still draws no row while the
// engine loads; the commit that draws the rows once it has loaded holds every row's words and the
// held chip's name, read at the landing's first read of the addressed node's box, which is in a
// layout effect of that commit, before any frame. The control is the outline as it was: it drew
// the rows as the reads answered, before the engine had loaded, and the case fails.
test("rows 1 and 2: the outline draws no row while the Markdown engine loads, and its first drawing once the engine has loaded holds each row's words and each held chip's name", async () => {
  // Each comment row's words, and `c29`'s chip's name, at the first read of `c30`'s box.
  let atFirstRead: { readonly chip: string; readonly words: Record<string, string> } | undefined;
  layout.restore();
  layout = layoutByHand({
    band: true,
    height: (row) => {
      if (atFirstRead === undefined && row.getAttribute("data-node-id") === "c30") {
        atFirstRead = {
          chip:
            outlineRow(document.body, "c29")?.querySelector("[data-chip-name]")?.textContent ?? "",
          words: commentRowsNow(),
        };
      }
      return ROW_PX;
    },
  });
  restores.push(layout.restore);
  const root = issueOf({ chip: true, read: true });
  const engine = holdEngine();
  const named = root.children[30];
  if (named === undefined) throw new Error("the tree holds no 31st comment");
  const outline = drawOutline(
    { placesSettled: false, reveal: [root, named], root },
    { heldChips: true }
  );
  const { container } = outline.view;
  try {
    await act(async () => outline.redraw({ placesSettled: true }));
    expect(
      outlineRows(container),
      "the outline drew rows once the reads answered, with the engine still loading"
    ).toEqual([]);

    await engine.land();
    const drawn = outlineRows(container);
    expect(drawn, "the first drawing drew no row of the addressed node").toContain("c30");
    expect(drawn, "the first drawing drew the row whose chip is held").toContain("c29");
    expect(
      atFirstRead?.words,
      "the commit that first drew the rows drew a row without its words"
    ).toEqual(
      Object.fromEntries(
        // Each comment's words as the engine draws them: its id with no asterisks.
        drawn.filter((id) => id.startsWith("c")).map((id) => [id, `The comment ${id}.`])
      )
    );
    expect(
      atFirstRead?.chip,
      "the commit that first drew the rows drew the held chip without its name"
    ).toBe(chipName(parseNodeReference(specRef("r1")), STATEMENT_WORDS));
  } finally {
    outline.view.unmount();
  }
});

// Where the engine's load fails, the rows wait for nothing more: they are drawn in the commit of
// the failure, before any slice or frame runs, and each draws its words as the characters its
// author wrote, the asterisks among them, as a row draws a text with no engine (`RowText`). The
// rows are of a read that sends no reading of their words, which is the row that reads the
// engine's load through the exports this file stands a failed load in for.
test("row 3: where the Markdown engine's load fails, the outline draws its rows at once, each in its literal text", async () => {
  const root = issueOf({ chip: false, read: false });
  const engine = holdEngine();
  const outline = drawOutline({ placesSettled: false, root });
  const { container } = outline.view;
  try {
    await act(async () => outline.redraw({ placesSettled: true }));
    expect(
      outlineRows(container),
      "the outline drew rows once the reads answered, with the engine still loading"
    ).toEqual([]);

    await engine.fail();
    const drawn = outlineRows(container);
    expect(drawn, "the outline drew no row once the engine's load failed").toContain("c00");
    expect(commentRowsNow(), "a row drew its words other than as their literal text").toEqual(
      Object.fromEntries(drawn.map((id) => [id, commentText(id)]))
    );
  } finally {
    outline.view.unmount();
  }
});

// Row 4. The load the page started neither answers nor fails: a second after the reads that place
// the rows have answered (`ENGINE_WAIT_MS`, on a fake clock only the case moves), it counts as
// failed, and the rows are drawn then, each in its literal text; their words land once the engine
// does. The rows are of a read that sends no reading of their words, whose text reads the load
// through the exports this file stands a hung load in for (`useLoadedEngine`); a row with a reading
// is `outline-engine-bound.test.tsx`'s, in a file that never loads the engine. The control waits
// on the load without a bound: no row is drawn at the bound, and the case fails.
test("row 4: where the Markdown engine's load hangs, the outline draws its rows a second after its reads answered, each in its literal text, and its words land with the engine", async () => {
  const root = issueOf({ chip: false, read: false });
  const engine = holdEngine();
  jest.useFakeTimers();
  const outline = drawOutline({ placesSettled: false, root });
  const { container } = outline.view;
  try {
    act(() => outline.redraw({ placesSettled: true }));
    act(() => {
      jest.advanceTimersByTime(ENGINE_WAIT_MS - 1);
    });
    expect(outlineRows(container), "the outline drew rows before the bound").toEqual([]);
    act(() => {
      jest.advanceTimersByTime(1);
    });
    const drawn = outlineRows(container);
    expect(drawn, "the outline drew no row at the bound").toContain("c00");
    expect(commentRowsNow(), "a row drew its words other than as their literal text").toEqual(
      Object.fromEntries(drawn.map((id) => [id, commentText(id)]))
    );
    jest.useRealTimers();
    await engine.land();
    expect(commentRowsNow(), "a row's words did not land with the engine").toEqual(
      Object.fromEntries(drawn.map((id) => [id, `The comment ${id}.`]))
    );
  } finally {
    outline.view.unmount();
  }
});

// Row 5. A tree drawn with no `IssuePage` above it - a slot, a stage, a view's own case - started
// no load, so its rows wait on none: they are drawn in the commit in which the reads that place
// them answer, the engine's load still out, as before the gate.
test("row 5: a tree drawn with no page above it draws its rows as its reads answer, with the engine's load still out", async () => {
  const root = issueOf({ chip: false, read: true });
  const loaded = spyOn(markdownEngine, "loadedEngine").mockReturnValue(undefined);
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer").mockReturnValue(
    new Promise<void>(() => {})
  );
  restores.push(() => {
    loaded.mockRestore();
    warm.mockRestore();
  });
  const outline = drawOutline({ placesSettled: false, root });
  try {
    expect(pageRequestedEngine(), "a page above the tree requested the engine").toBe(false);
    act(() => outline.redraw({ placesSettled: true }));
    expect(
      outlineRows(outline.view.container),
      "the tree waited on a load no page started"
    ).toContain("c00");
  } finally {
    outline.view.unmount();
  }
});

const ALICE_KEY = userPreferenceStorageKey("alice", "issue.page");

/** Draws `IssuePage` in a route, as the app does, for alice, signed in, with `choice` stored as
 *  her page, at an address that names no issue, as `issue-page-typeface.test.tsx` draws it. */
function pageFor(choice: "outline" | "tabs") {
  window.localStorage.setItem(ALICE_KEY, choice);
  restores.push(() => window.localStorage.removeItem(ALICE_KEY));
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={client}>
        <Suspense fallback={<p>loading</p>}>
          <Routes>
            <Route element={<IssuePage />} path="*" />
          </Routes>
        </Suspense>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// Row 1's request: where the setting selects the new page, `IssuePage`'s render starts the
// engine's load while the new page's lazy chunk is still loading, which the outline then waits on.
test("row 1: where the setting selects the new page, IssuePage's render requests the Markdown engine while the lazy page is still loading", async () => {
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer");
  restores.push(() => warm.mockRestore());
  const view = pageFor("outline");
  try {
    expect(view.getByText("loading"), "the new page's chunk has not arrived").toBeDefined();
    expect(pageRequestedEngine(), "the new page's render requested no engine").toBe(true);
    expect(warm, "the new page's render started no load of the engine").toHaveBeenCalled();
  } finally {
    view.unmount();
    // The lazy chunk `IssuePage` began to import arrives inside `act`. The import is dynamic on
    // purpose: a static one would load the chunk before the row renders, and nothing would suspend.
    await act(async () => {
      await import("./IssueOutlinePage");
    });
  }
});

// Row 6. Where the setting selects today's page, `IssuePage` requests no engine and loads nothing
// new (R6). The assertion is on `IssuePage`'s own request: today's page may warm the engine
// elsewhere (`DeploymentResilience.tsx`). The control requests the engine whatever the choice, and
// the case fails.
test("row 6: where the setting selects today's page, IssuePage requests no Markdown engine", () => {
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer");
  restores.push(() => warm.mockRestore());
  const view = pageFor("tabs");
  try {
    expect(pageRequestedEngine(), "today's page requested the engine").toBe(false);
    expect(warm, "today's page started a load of the engine").not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});
