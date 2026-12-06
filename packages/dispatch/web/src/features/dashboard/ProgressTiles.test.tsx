import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { IssueAskRow, IssueDetails, ReferenceTargets } from "../../api/types";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { DASHBOARD_WORDS, NODE_TYPE_NAMES } from "../issue-page/page-words";
import { Publisher, publishedNames } from "../issue-page/projection-fixture";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { buildDispatchReference } from "../refs/routes";
import asksOpenBody from "./fixtures/asks-open.json";
import issueBody from "./fixtures/issue.json";
import { Tiles } from "./ProgressTiles";
import { TILE_LIST_STEP } from "./tiles";

const ISSUE: IssueDetails = issueBody as unknown as IssueDetails;
const ASKS: readonly IssueAskRow[] = asksOpenBody as unknown as IssueAskRow[];
const READER = "alice";

/** The open asks the questions tile counts for the reader: those whose turn is not theirs. */
const COUNTED = ASKS.filter(
  (ask) => ask.waiting_on !== "human" || ask.waiting_on_person !== READER
);

/** Dashboard's tiles, with the page's batched read published as naming each counted ask by
 *  `words(ask)` and citing it as one session's, and the questions tile pressed open: the words of
 *  each link of its list, read once `ready` holds of them. */
async function questionsList(
  words: (ask: IssueAskRow) => string,
  ready: (drawn: readonly (string | null)[]) => void
): Promise<void> {
  const author = { id: "dashboard-planner", kind: "session" } as const;
  const reference = (ask: IssueAskRow) =>
    buildDispatchReference({ id: ask.id, key: ISSUE.key, kind: "ask" });
  const published = publishedNames(new Map(COUNTED.map((ask) => [reference(ask), words(ask)])), {
    cited: new Map(COUNTED.map((ask) => [reference(ask), { author }])),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <Publisher published={published} />
        <Tiles asks={ASKS} coverage={undefined} issue={ISSUE} results={undefined} viewer={READER} />
      </AppProviders>
    </MemoryRouter>
  );
  try {
    const name = DASHBOARD_WORDS.tiles.questions;
    await userEvent
      .setup()
      .click(screen.getByRole("button", { name: new RegExp(`^${name}`, "u") }));
    const list = screen.getByRole("list", { name });
    await waitFor(() =>
      ready(
        within(list)
          .getAllByRole("link")
          .map((link) => link.textContent)
      )
    );
  } finally {
    view.unmount();
  }
}

// One asker's questions named by their citations would all read the same words ("ACME-1 ·
// question by …"), and a reader could not tell which question each link opens.
test("the open questions' list names each ask by its question, never by its citation", async () => {
  expect(COUNTED.length).toBeGreaterThan(1);
  await questionsList(
    (ask) => ask.question,
    (drawn) => expect(drawn).toEqual(COUNTED.map((ask) => ask.question))
  );
});

// An ask whose words have not projected - here a reading that projects to none - reads the
// page's word for an ask, as every entry does before the batched read answers, and never its
// citation, which the store holds from the read's facts alone. The first ask's question is
// drawn in the same answer, so the list is read once the store holds both.
test("an open question whose words have not projected reads the word for an ask, not its citation", async () => {
  const [first] = COUNTED;
  if (first === undefined) throw new Error("the fixture counts no open question");
  await questionsList(
    (ask) => (ask === first ? ask.question : ""),
    (drawn) =>
      expect(drawn).toEqual(
        COUNTED.map((ask) => (ask === first ? ask.question : NODE_TYPE_NAMES.ask))
      )
  );
});

// The names of a tile's list on the new issue page (dispatch://INFRA-6679 K5): the page's first
// load names none of them, a tile names the twenty entries it draws as it opens, and the press
// under them names the next twenty. A tile closed and opened again draws its names from the
// cache and reads nothing.

/** How many children the issue holds, each done: five more than one step of a tile's list, so
 *  its opening draws twenty and the press under them draws five. */
const CHILDREN = TILE_LIST_STEP + 5;

/** The issue the tiles are drawn from: its children are done, and the Children tile lists
 *  them. Their keys are of one length, so their order is their number's. */
const DONE_CHILDREN_ISSUE: IssueDetails = {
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
  const one = DONE_CHILDREN_ISSUE.children?.[at];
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
          issue={DONE_CHILDREN_ISSUE}
          names="drawn"
          results={undefined}
          viewer={READER}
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
