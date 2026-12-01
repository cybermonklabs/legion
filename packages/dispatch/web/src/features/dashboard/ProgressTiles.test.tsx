/**
 * The names of a tile's list on the new issue page (dispatch://INFRA-6679 K5): the page's first
 * load names none of them, a tile names the twenty entries it draws as it opens, and the press
 * under them names the next twenty. A tile closed and opened again draws its names from the
 * cache and reads nothing.
 */
import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { IssueDetails, ReferenceTargets } from "../../api/types";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { DASHBOARD_WORDS } from "../issue-page/page-words";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { buildDispatchReference } from "../refs/routes";
import { Tiles } from "./ProgressTiles";
import { TILE_LIST_STEP } from "./tiles";

/** How many children the issue holds, each done: five more than one step of a tile's list, so
 *  its opening draws twenty and the press under them draws five. */
const CHILDREN = TILE_LIST_STEP + 5;

/** The issue the tiles are drawn from: its children are done, and the Children tile lists
 *  them. Their keys are of one length, so their order is their number's. */
const ISSUE: IssueDetails = {
  ...issueDetails(),
  children: Array.from({ length: CHILDREN }, (_, at) => ({
    active_at: "2026-11-05T00:00:00Z",
    assignee: null,
    claim: undefined,
    external_links: [],
    key: `CORE-1${String(at + 10)}`,
    number: at + 110,
    status: "done",
    subtree_done: 0,
    subtree_total: 0,
    title: `the child CORE-1${String(at + 10)}`,
  })),
};

/** The child at `at`, as the issue read lists it. */
function child(at: number): { readonly key: string; readonly title: string } {
  const one = ISSUE.children?.[at];
  if (one === undefined) throw new Error(`The issue holds no child at ${at}.`);
  return one;
}

/** The address of the child at `at`, as a tile's entry links it. */
function childRef(at: number): string {
  return buildDispatchReference({ key: child(at).key, kind: "issue" });
}

/** The addresses of the children from `from` up to but not including `to`, sorted as a names
 *  read asks for them (`referenceTargetsQuery`). */
function refs(from: number, to: number): string[] {
  return Array.from({ length: to - from }, (_, at) => childRef(from + at)).sort();
}

/** The tiles drawn as the new page draws them, naming what they draw. */
function drawTiles() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <Tiles
          asks={[]}
          coverage={undefined}
          issue={ISSUE}
          names="drawn"
          results={undefined}
          viewer="alice"
        />
      </AppProviders>
    </MemoryRouter>
  );
  return { client, view };
}

/** The control that opens the Children tile's list. */
function childrenTileControl(): HTMLElement {
  const control = screen
    .getAllByRole("button")
    .find((one) => one.textContent?.startsWith(DASHBOARD_WORDS.tiles.children) === true);
  if (control === undefined) throw new Error("the tiles draw no Children control");
  return control;
}

test("a tile names the twenty entries it draws as it opens, and the next twenty at the press", async () => {
  const user = userEvent.setup();
  // The names read answers for each address it is asked for, as the server does; a child of the
  // issue is drawn by the title the issue read holds, once this read has answered for it.
  const names = spyOn(api, "getReferenceTargets").mockImplementation(
    async (asked: readonly string[]): Promise<ReferenceTargets> => ({
      targets: asked.map((ref) => ({ gone: false, kind: "issue", name: ref, ref })),
    })
  );
  const drawn = drawTiles();
  try {
    // The tiles shut: the page names no entry of them.
    await act(async () => Bun.sleep(20));
    expect(names, "a shut tile read the names of its entries").not.toHaveBeenCalled();

    // The opening draws the first twenty and names those alone.
    await user.click(childrenTileControl());
    const list = screen.getByRole("list", { name: DASHBOARD_WORDS.tiles.children });
    expect(within(list).getAllByRole("listitem").length).toBe(TILE_LIST_STEP);
    await waitFor(() => expect(names).toHaveBeenCalledTimes(1));
    expect(names.mock.calls[0]?.[0]).toEqual(refs(0, TILE_LIST_STEP));
    expect(names.mock.calls[0]?.[0], "the opening named an entry past the twentieth").not.toContain(
      childRef(TILE_LIST_STEP)
    );
    await screen.findByText(child(0).title);

    // The press under the rows draws the next entries and names those alone.
    await user.click(screen.getByRole("button", { name: /^Show the next 20/ }));
    await waitFor(() => expect(names).toHaveBeenCalledTimes(2));
    expect(names.mock.calls[1]?.[0]).toEqual(refs(TILE_LIST_STEP, CHILDREN));
    await screen.findByText(child(TILE_LIST_STEP).title);
    expect(within(list).getAllByRole("listitem").length).toBe(CHILDREN);

    // Shut and opened again, the list draws its names from the cache and reads nothing.
    await user.click(childrenTileControl());
    await user.click(childrenTileControl());
    await act(async () => Bun.sleep(20));
    expect(names, "the tile opened again read its names a second time").toHaveBeenCalledTimes(2);
    await screen.findByText(child(0).title);
  } finally {
    drawn.view.unmount();
    names.mockRestore();
  }
});
