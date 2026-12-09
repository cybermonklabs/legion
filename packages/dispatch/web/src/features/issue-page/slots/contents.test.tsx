import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import {
  act,
  cleanup,
  // biome-ignore lint/style/noRestrictedImports: a click with each modifier and with button 1, which a link's own handler reads off the click alone; user-event sends a non-primary press as auxclick, no click
  fireEvent,
  type RenderResult,
  render,
  waitFor,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import HistoryItemList from "happy-dom/lib/history/HistoryItemList.js";
import type { ReactNode } from "react";
import {
  BrowserRouter,
  createPath,
  MemoryRouter,
  type NavigateFunction,
  useLocation,
  useNavigate,
  useNavigationType,
} from "react-router-dom";
import { afterFrameAndTasks } from "../../../__tests__/frames";
import { installIntersectionObserver } from "../../../__tests__/intersection-observer";
import { api } from "../../../api/client";
import type { ArtifactBlock, IssueAskRow, IssueDetails } from "../../../api/types";
import { KEY } from "../../decision-card/decision-fixture";
import { answeredAsk } from "../../inbox/ask-card-fixture";
import { buildIssuePath, parseIssuePath } from "../../refs/page-routes";
import { useKeymapScope } from "../../shell/keymap";
import { useWatchReaderPlace } from "../current-point";
import { artifact, issueDetails, SPEC_SLUG, specRef } from "../decisions-filter/decisions-fixtures";
import { headingAt } from "../heading-line";
import { IssueLink } from "../IssueLink";
import {
  HEADING_LINE_HEIGHT_PROPERTY,
  IDENTITY_HEIGHT_PROPERTY,
  publishHeadingHeads,
} from "../identity-block";
import { presetPath } from "../issue-address";
import { readComment, TWO_THREADS } from "../outline-fixtures";
import { drawReaderNavigation, readerColumn } from "../reader-entry-fixture";
import { readerPlaceNode } from "../reader-place-node";
import { landOnReadersRow } from "../readers-row-landing";
import { type ReaderRow, recordedRowOf } from "../readers-row-record";
import { blockNodeId } from "../statement-rules";
import { focusAsOpening } from "../tree-focus";
import { NO_STATEMENT_GROUP } from "../verification-filter/no-statement-group";
import { check, VERIFICATION_SLUG } from "../verification-filter/verification-fixtures";
import { ContentsSlot } from "./contents";
import { ProvidersSlot } from "./providers";
import { StageSlot } from "./stage";
import { AppProviders, commentGone, focusedRow, rowTakesFocus, stubReads } from "./stage-fixtures";
import { ViewRowSlot } from "./view-row";

/**
 * A choice of a Contents entry writes one entry of the reader's history (plan v22 of
 * dispatch://INFRA-6968, check `c-contents-back`): the address of the entry's node in the
 * conversation, which the outline lands on, so the browser's Back comes back to the address and
 * the row the reader had before the choice, and Forward to the entry's. The page's stage and its
 * Contents slot are drawn side by side, as the Contents pane stands beside the outline, over the
 * issue's two threads (`TWO_THREADS`), each begun by the reader.
 */

let stubs: { mockRestore(): void }[] = [];
beforeEach(() => {
  stubs = stubReads();
  // The spy `stubReads` set, which `spyOn` hands back, so the `afterEach` restores it.
  spyOn(api, "listComments").mockResolvedValue([...TWO_THREADS]);
});
afterEach(() => {
  cleanup();
  for (const stub of stubs) stub.mockRestore();
});

/** What the router holds as the page draws: the address, the entry's key and what it holds
 *  besides its address, the move that made it by the router's word for it ("PUSH", "REPLACE",
 *  "POP"), and the call that moves it, as the browser's Back and Forward do. */
interface Held {
  address?: string;
  key?: string;
  move?: string;
  navigate?: NavigateFunction;
  state?: unknown;
}

/** The page's stage and its Contents slot at the address the router holds, under the page's own
 *  providers and in the issue's keymap scope, as the page's root draws them: the route read from
 *  the address at every render. With `watchesPlace`, in the page's frame and its content column,
 *  with the watch of the reader's place the view row's slot keeps (`useWatchReaderPlace`). With
 *  `viewRow`, under the view row itself, which draws the Outline control where no pane stands. */
function AddressedPage({
  held,
  issue,
  viewRow = false,
  watchesPlace = false,
}: {
  held: Held;
  issue: IssueDetails;
  viewRow?: boolean;
  watchesPlace?: boolean;
}): ReactNode {
  const location = useLocation();
  held.address = createPath(location);
  held.key = location.key;
  held.move = useNavigationType();
  held.navigate = useNavigate();
  held.state = location.state;
  useKeymapScope("issue");
  const route = parseIssuePath(location.pathname, location.search);
  if (route === undefined) throw new Error(`${location.pathname} names no route`);
  const page = (
    <ProvidersSlot issue={issue} route={route}>
      {viewRow ? <ViewRowSlot issue={issue} route={route} /> : null}
      <StageSlot issue={issue} route={route} />
      <ContentsSlot issue={issue} route={route} />
    </ProvidersSlot>
  );
  if (!watchesPlace) return page;
  return (
    <div data-issue-page="">
      <PlaceWatch />
      <div data-testid="issue-column">{page}</div>
    </div>
  );
}

/** The watch of the reader's place on the page, at an address that names no node. */
function PlaceWatch(): ReactNode {
  useWatchReaderPlace(undefined);
  return null;
}

/** How `drawPage` draws the page beyond its address: the router's history kept in memory, or in
 *  the window's own (`"window"`), as the app's router keeps it (`BrowserRouter`), for a case that
 *  reads what the page writes there behind the router's back, which then puts the window's
 *  address back once it ends; and with `viewRow`, under the view row (`AddressedPage`). */
interface PageOptions {
  readonly history?: "memory" | "window";
  readonly initialState?: unknown;
  readonly viewRow?: boolean;
}

/** The page of `issue` (`issueDetails()` where none is given) at `address` (`PageOptions`), what
 *  its router holds, and its query client. */
function drawPage(
  address: string,
  watchesPlace = false,
  issue: IssueDetails = issueDetails(),
  { history = "memory", initialState, viewRow = false }: PageOptions = {}
): { client: QueryClient; held: Held; view: RenderResult } {
  const held: Held = {};
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const page = (
    <AppProviders client={client}>
      <AddressedPage held={held} issue={issue} viewRow={viewRow} watchesPlace={watchesPlace} />
    </AppProviders>
  );
  if (history === "window") {
    // happy-dom 20.14's HistoryItemList.replace truncates forward entries as push would.
    // A browser's replaceState keeps them. Correct that one primitive, not the router or the
    // page's writes: the last-place cases must still traverse the original destination entry.
    stubs.push(
      spyOn(HistoryItemList.prototype, "replace").mockImplementation(function (
        this: HistoryItemList,
        entry: Parameters<HistoryItemList["replace"]>[0]
      ) {
        const at = this.items.indexOf(this.currentItem);
        if (at === -1) throw new Error("The current history entry is missing");
        this.items[at] = entry;
        this.currentItem = entry;
      })
    );
    window.history.replaceState(initialState ?? null, "", address);
  }
  const view = render(
    history === "window" ? (
      <BrowserRouter>{page}</BrowserRouter>
    ) : (
      <MemoryRouter initialEntries={[address]}>{page}</MemoryRouter>
    )
  );
  return { client, held, view };
}

/** The Contents entry of thread `id`, once the list draws it. */
function entryOf(view: RenderResult, id: string): Promise<HTMLElement> {
  return waitFor(() => {
    const entry = view.container.querySelector<HTMLElement>(`[data-contents-entry="${id}"]`);
    expect(entry, `the Contents list draws no entry of ${id}`).not.toBeNull();
    return entry as HTMLElement;
  });
}

/** The outline's row of thread `id`. */
function rowOf(id: string): string {
  return `[data-issue-body] [data-node-row][data-node-id="${id}"]`;
}

/** Moves the router by `delta` entries, as the browser's Back (-1) and Forward (1) do. */
function go(held: Held, delta: number): Promise<void> {
  return act(async () => {
    await held.navigate?.(delta);
  });
}

const CONVERSATION = presetPath(KEY, "conversation");

/** The address of the second thread's entry, its comment's own (`conversationPath`). */
const ENTRY_ADDRESS = buildIssuePath({ id: "head-b", key: KEY, kind: "comment" });

/**
 * Chooses the second thread's entry on the page drawn at `before`, where the reader has the row
 * of `had`, and holds what the choice writes: one entry of the history pushed at the entry's
 * address, whose row takes the focus; Back to `before`, the address the reader was at, with the
 * focus on `had`'s row again; Forward to the entry's address, with the focus on its row. One
 * entry, since a replace would leave nothing to go back to and two pushes would come back to the
 * first.
 */
async function expectBackAndForward(
  { held, view }: { held: Held; view: RenderResult },
  user: UserEvent,
  before: string,
  had: string
): Promise<void> {
  await user.click(await entryOf(view, "head-b"));
  await waitFor(() =>
    expect(held.address, "the choice wrote no address of the entry's node").toBe(ENTRY_ADDRESS)
  );
  expect(held.move, "the choice replaced the address the reader was at").toBe("PUSH");
  await rowTakesFocus(view, rowOf("head-b"), "the choice of the second thread's entry");

  await go(held, -1);
  expect(held.address, "Back did not come back to the address before the choice").toBe(before);
  await rowTakesFocus(view, rowOf(had), `Back, to the row of ${had} the reader had`);

  await go(held, 1);
  expect(held.address, "Forward did not come back to the entry's address").toBe(ENTRY_ADDRESS);
  await rowTakesFocus(view, rowOf("head-b"), "Forward");
}

// From the address of the first thread, the row the reader has is the one the address landed on.
test("a Contents entry chosen pushes one history entry at its node's address, and Back and Forward land on the row before and on the entry's", async () => {
  const user = userEvent.setup();
  const before = `${CONVERSATION}?comment=head-a`;
  const page = drawPage(before);
  try {
    await rowTakesFocus(page.view, rowOf("head-a"), "the address of the first thread");
    await expectBackAndForward(page, user, before, "head-a");
  } finally {
    cleanup();
  }
});

// Conversation's own address names no node, so Back lands on the row the choice recorded on its
// entry: the first row, which the page opened with the focus on.
test("from Conversation's own address, Back after a Contents entry chosen lands on the row the reader had", async () => {
  const user = userEvent.setup();
  const page = drawPage(CONVERSATION);
  try {
    await rowTakesFocus(page.view, rowOf("head-a"), "the page's opening");
    await expectBackAndForward(page, user, CONVERSATION, "head-a");
  } finally {
    cleanup();
  }
});

// The reader moved the focus by a key after the address landed: Back lands on the row they moved
// to, which the choice recorded on its entry, and not on the node the address names.
test("after a key moved the focus from the address's row, Back after a Contents entry chosen lands on the row it moved to", async () => {
  const user = userEvent.setup();
  const before = `${CONVERSATION}?comment=head-a`;
  const page = drawPage(before);
  try {
    await rowTakesFocus(page.view, rowOf("head-a"), "the address of the first thread");
    await user.keyboard("{ArrowDown}");
    await rowTakesFocus(page.view, rowOf("reply-a"), "Down from the first thread's row");
    await expectBackAndForward(page, user, before, "reply-a");
  } finally {
    cleanup();
  }
});

// Check `c-contents-back` at the page's very top: a reader who left the page at 0 px had its top,
// not the place of the row the focus was on, so Back gives the top back, the focus on that row.
// A reader scrolled down is landed on the row by the page's one rule, which leaves the page
// where the row stands on the screen.
test("Back after a Contents entry chosen at the page's top gives the top back, and from further down lands on the row", async () => {
  const user = userEvent.setup();
  for (const [from, after] of [
    [0, 0],
    [300, 900],
  ] as const) {
    const page = drawPage(CONVERSATION);
    try {
      await rowTakesFocus(page.view, rowOf("head-a"), "the page's opening");
      window.scrollTo(0, from);
      await user.click(await entryOf(page.view, "head-b"));
      await rowTakesFocus(page.view, rowOf("head-b"), "the choice of the second thread's entry");
      // The entry's row, landed on, stands down the page.
      window.scrollTo(0, 900);
      await go(page.held, -1);
      await rowTakesFocus(page.view, rowOf("head-a"), `Back, from ${from} px`);
      await waitFor(() =>
        expect(window.scrollY, `Back from a page left at ${from} px`).toBe(after)
      );
    } finally {
      window.scrollTo(0, 0);
      cleanup();
    }
  }
});

// Check `c-contents-back` at the page's very top, as a phone draws it: the first thread's row
// stands 595 px down under the header, and its body, which opens with the focus, takes it past
// the screen's foot a turn after the commit that focuses it. The row a landing at the top
// focuses places nothing of its own until the reader acts, so Back keeps the top: placed as its
// body opened, it put the page back at 595 px at 390 by 844.
test("Back after a Contents entry chosen at the page's top keeps the top as the row's body opens", async () => {
  const user = userEvent.setup();
  const original = globalThis.ResizeObserver;
  globalThis.ResizeObserver = class {
    constructor(private readonly report: ResizeObserverCallback) {}
    disconnect(): void {}
    observe(target: Element): void {
      if (!target.matches("[data-node-row]")) return;
      queueMicrotask(() => this.report([], this as unknown as ResizeObserver));
    }
    unobserve(): void {}
  } as unknown as typeof ResizeObserver;
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.matches('[data-node-row][data-node-id="head-a"]')
      ? new DOMRect(0, 595, 300, 400)
      : new DOMRect(0, 0, 0, 0);
  });
  const page = drawPage(CONVERSATION);
  try {
    await rowTakesFocus(page.view, rowOf("head-a"), "the page's opening");
    await user.click(await entryOf(page.view, "head-b"));
    await rowTakesFocus(page.view, rowOf("head-b"), "the choice of the second thread's entry");
    await go(page.held, -1);
    await rowTakesFocus(page.view, rowOf("head-a"), "Back, from the page's top");
    await afterFrameAndTasks();
    expect(window.scrollY, "Back from the page's top left it scrolled").toBe(0);
  } finally {
    window.scrollTo(0, 0);
    cleanup();
    boxes.mockRestore();
    globalThis.ResizeObserver = original;
  }
});

// Check `c-contents-back` from a scrolled place: the page opened with the focus on the first
// thread's row, and the reader scrolled on with a wheel, which moves no focus, to the first
// thread's reply. The row they had is the one on the screen, which the page's watch of their
// place reads (here, the reply alone), and not the focused row far above it: Back lands there.
test("Back after a Contents entry chosen far below the focused row lands on the row the reader had scrolled to", async () => {
  const user = userEvent.setup();
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver = class {
    constructor(private readonly report: IntersectionObserverCallback) {}
    disconnect(): void {}
    observe(target: Element): void {
      if (target.getAttribute("data-node-id") !== "reply-a") return;
      this.report(
        [{ isIntersecting: true, target } as IntersectionObserverEntry],
        this as unknown as IntersectionObserver
      );
    }
    takeRecords(): IntersectionObserverEntry[] {
      return [];
    }
    unobserve(): void {}
  } as unknown as typeof IntersectionObserver;
  // The first thread's row stands 2,000 px above the screen, and its reply stands on it, where
  // the watch of the reader's place finds it: a place the watch names is recorded only where it
  // stands on the screen (`readers-row-record.ts`'s `placeDrawing`).
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.matches(rowOf("head-a").replace("[data-issue-body] ", ""))) {
      return new DOMRect(0, -2000, 300, 100);
    }
    return this.matches(rowOf("reply-a").replace("[data-issue-body] ", ""))
      ? new DOMRect(0, 200, 300, 100)
      : new DOMRect(0, 0, 0, 0);
  });
  const page = drawPage(CONVERSATION, true);
  try {
    await rowTakesFocus(page.view, rowOf("head-a"), "the page's opening");
    await user.click(await entryOf(page.view, "head-b"));
    await rowTakesFocus(page.view, rowOf("head-b"), "the choice of the second thread's entry");
    await go(page.held, -1);
    await rowTakesFocus(page.view, rowOf("reply-a"), "Back, to the row the reader had scrolled to");
  } finally {
    cleanup();
    boxes.mockRestore();
    globalThis.IntersectionObserver = original;
  }
});

// The words filter goes with the reader to the entry's address, as it goes with every press of a
// view (`IssuePresets.tsx`). A second choice of the entry at its own address replaces it, as a link
// to the address the reader is at does, so Back still comes back to where the reader was before
// the first.
test("a Contents entry chosen keeps the words filter, and chosen again at its own address writes no second entry", async () => {
  const user = userEvent.setup();
  const before = `${CONVERSATION}?q=words`;
  const { held, view } = drawPage(before);
  try {
    const pushed = `${buildIssuePath({ id: "head-b", key: KEY, kind: "comment" })}?q=words`;
    await user.click(await entryOf(view, "head-b"));
    await waitFor(() =>
      expect(
        held.address,
        "the choice wrote no address of the entry's node with the words filter on it"
      ).toBe(pushed)
    );
    expect(held.move).toBe("PUSH");
    await rowTakesFocus(view, rowOf("head-b"), "the choice of the entry under the words filter");

    await user.click(await entryOf(view, "head-b"));
    await waitFor(() =>
      expect(held.move, "the choice at the entry's own address pushed it again").toBe("REPLACE")
    );
    expect(held.address).toBe(pushed);
    await rowTakesFocus(view, rowOf("head-b"), "the entry chosen again");

    await go(held, -1);
    expect(
      held.address,
      "Back after the second choice did not come back to the address before the first"
    ).toBe(before);
  } finally {
    cleanup();
  }
});

// A press on a line of a view's index writes one entry of the reader's history as a Contents
// entry's does (INFRA-6968's design part 3.3, check `c-contents-back`): from Spec's sheet at 390
// px, Back left the issue, since the press scrolled the group and wrote none. The page's stage and
// its Contents slot are drawn side by side over the spec's three statements.

/** The block ids of the spec's three statements. */
const STATEMENTS = ["r1", "r2", "r3"] as const;

/** One typed block of a document as the blocks read answers it, of `type`, with the statements
 *  of the spec it serves (`serves`, a `block[]` pointer), by their block ids, where it serves
 *  any. */
function typedBlock(id: string, type: string, serves: readonly string[] = []): ArtifactBlock {
  return {
    attributes:
      serves.length === 0
        ? []
        : [{ kind: "block[]", name: "serves", value: serves.map(specRef).join(" ") }],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type,
  };
}

/** Answers the reads that hold the spec's statements: its blocks and the coverage read's text of
 *  each, which the tree places as the statements of the issue. */
function answerSpecReads(): void {
  spyOn(api, "getIssueCoverage").mockResolvedValue({
    gaps: [],
    has_plan: false,
    issue: KEY,
    requirements: STATEMENTS.map((block) => ({
      block_id: block,
      checks: 0,
      gaps: [],
      plan_tasks: 0,
      ref: specRef(block),
      text: `Statement ${block} stands on a row of its own.`,
    })),
    spec_artifact_id: "artifact-spec",
  });
  spyOn(api, "getArtifactBlocks").mockImplementation(async (id: string) =>
    id === "artifact-spec" ? STATEMENTS.map((block) => typedBlock(block, "requirement")) : []
  );
}

/** The line of the view's index for group `id`, once the index draws it. */
function indexLineOf(view: RenderResult, id: string): Promise<HTMLElement> {
  return waitFor(() => {
    const line = view.container.querySelector<HTMLElement>(`[data-index-entry="${id}"]`);
    expect(line, `the view's index draws no line of ${id}`).not.toBeNull();
    return line as HTMLElement;
  });
}

const SPEC = presetPath(KEY, "spec");

test("a press on a line of Spec's index pushes one history entry at the statement's block, Back comes back to the address before it, Forward to the statement's", async () => {
  answerSpecReads();
  const user = userEvent.setup();
  // The state the Filter menu has on goes with the reader, as it does to a Contents entry's.
  const before = `${SPEC}?state=no_check`;
  const { held, view } = drawPage(before);
  try {
    const second = blockNodeId(SPEC_SLUG, "r2");
    await user.click(await indexLineOf(view, second));
    const pushed = `${SPEC}?state=no_check#b-r2`;
    await waitFor(() =>
      expect(held.address, "the press wrote no address of the statement's block").toBe(pushed)
    );
    expect(held.move, "the press replaced the address the reader was at").toBe("PUSH");

    await go(held, -1);
    expect(held.address, "Back did not come back to the address before the press").toBe(before);
    expect(held.move).toBe("POP");

    await go(held, 1);
    expect(held.address, "Forward did not come back to the statement's address").toBe(pushed);

    // A second press of the line at its own address writes no second entry, as a Contents
    // entry's second choice writes none, so Back still comes back to where the reader was.
    await user.click(await indexLineOf(view, second));
    await waitFor(() =>
      expect(held.move, "the press at the line's own address pushed it again").toBe("REPLACE")
    );
    expect(held.address).toBe(pushed);
    await go(held, -1);
    expect(held.address, "Back after the second press did not come back to the first address").toBe(
      before
    );
  } finally {
    cleanup();
  }
});

/** The issue's asks as the asks read answers them: one still open, and one the reader answered,
 *  so Decisions draws the parts of open questions and the reader's own. */
const ASKED: readonly IssueAskRow[] = [
  answeredAsk({ id: "ask-open", answer: null, question: "Which flag?", state: "open" }),
  answeredAsk({ id: "ask-answered" }),
].map((asked) => ({ ...asked, last_reply: null }));

// A Decisions part is a group of no node of the tree, so it has a fixed address of its own,
// `#part-<part>` (the architect's answer, dispatch://INFRA-6968/comment/664ce442-770e-4658-9639-
// 570d7e51d40c, choice B), which the press writes as one entry of the history: Back comes back to
// the address before it, and Forward to the part's, which names it, where the view's own address
// named no group and Forward depended on the landing's state.
test("a press on a line of Decisions' index pushes one history entry at the part's fixed address, and Back and Forward move between it and the address before", async () => {
  spyOn(api, "listIssueAsks").mockResolvedValue([...ASKED]);
  const user = userEvent.setup();
  const before = `${presetPath(KEY, "decisions")}?q=flag`;
  const { held, view } = drawPage(before);
  try {
    await user.click(await indexLineOf(view, "open_questions"));
    const pushed = `${presetPath(KEY, "decisions")}?q=flag#part-open_questions`;
    await waitFor(() =>
      expect(
        held.address,
        "the press wrote no fixed address of the part, with the words kept"
      ).toBe(pushed)
    );
    expect(held.move, "the press replaced the address the reader was at").toBe("PUSH");

    await go(held, -1);
    expect(held.address, "Back did not come back to the address before the press").toBe(before);
    await go(held, 1);
    expect(held.address, "Forward did not come back to the part's address").toBe(pushed);
  } finally {
    cleanup();
  }
});

/** The row of node `id` that Decisions draws. */
function decisionsRowOf(id: string): string {
  return `[data-decisions-body] [data-node-row][data-node-id="${id}"]`;
}

// Check `c-contents-back`, row B8: the reader pressed a row of Decisions, then the "yours" line of
// its index, whose entry records no row, as a part is no node. Back gives the focus back to the
// row the press recorded on the entry it left, Forward lands on the part's first row, and Back
// again comes back to that same entry under the following it had at the first Back: the landing
// keyed on that following alone found the row taken and left the focus on the part's first row,
// 21,279 px above the screen on the preview.
test("Back, Forward and Back again from a line of Decisions' index each give the focus back to the row the reader pressed", async () => {
  spyOn(api, "listIssueAsks").mockResolvedValue([...ASKED]);
  const user = userEvent.setup();
  const before = presetPath(KEY, "decisions");
  const { held, view } = drawPage(before);
  try {
    const had = await waitFor(() => {
      const row = view.container.querySelector<HTMLElement>(decisionsRowOf("ask-open"));
      expect(row, "Decisions draws no row of the open question").not.toBeNull();
      return row as HTMLElement;
    });
    await user.click(had);
    await waitFor(() => expect(focusedRow(), "the press put no focus on its row").toBe("ask-open"));
    // The reader stands down the page, whose top is no place of theirs.
    window.scrollTo(0, 300);
    await user.click(await indexLineOf(view, "yours"));
    await waitFor(() => expect(held.address).toBe(`${before}#part-yours`));
    await rowTakesFocus(view, decisionsRowOf("ask-answered"), "the press of the part's line");

    await go(held, -1);
    expect(held.address, "Back did not come back to the address before the press").toBe(before);
    await rowTakesFocus(view, decisionsRowOf("ask-open"), "Back");
    await go(held, 1);
    await rowTakesFocus(view, decisionsRowOf("ask-answered"), "Forward");
    await go(held, -1);
    await rowTakesFocus(view, decisionsRowOf("ask-open"), "Back again, after Forward");
  } finally {
    window.scrollTo(0, 0);
    cleanup();
  }
});

// A press on a line of Decisions' index leaves the part at the top of the column, its top at the
// view row's foot, where the heading line names it (design part 3.3, row A9). The part's first row
// takes the focus there as a view's opening focus (`focusAsOpening`), which does not place the row
// itself: placed by the page's one rule, which clears the heading line as well, the row stood
// whole under the line and the part 18 px under the view row, and the line named the part before
// it, as the header's links did (`DecisionsFilterBody.tsx`'s `jumpToPart`). happy-dom lays
// nothing out, so the case lays the page out as a column - each group and each row at a place of
// its own, less how far the page has scrolled, which the page's own scrolls (`window.scrollBy`)
// move - under a band of 100 px and a heading line of 36 px.
test("a press on a line of Decisions' index leaves the part at the column's top, where the heading line names it", async () => {
  spyOn(api, "listIssueAsks").mockResolvedValue([...ASKED]);
  const user = userEvent.setup();
  const band = 100;
  const lineHeight = 36;
  const root = document.documentElement;
  root.style.setProperty(IDENTITY_HEIGHT_PROPERTY, `${band}px`);
  root.style.setProperty(HEADING_LINE_HEIGHT_PROPERTY, `${lineHeight}px`);
  root.style.setProperty("scroll-padding-top", `${band}px`);
  // Where each part stands on the page, 700 px apart; its heading takes 26 px, then its rows
  // follow 124 px apart.
  const parts = ["open_questions", "review", "yours", "agents"];
  let scrolled = 0;
  // On `Element.prototype`, which owns the method, as every case of this file and the reader-entry
  // fixture spy: a spy of another case on `HTMLElement.prototype`, once restored, would leave the
  // method as that prototype's own property and shadow this one in some orders of the file.
  const real = Element.prototype.getBoundingClientRect;
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const group = this.closest("[data-group]");
    const part = group?.getAttribute("data-group") ?? "";
    if (group === null || !parts.includes(part)) return real.call(this);
    const top = parts.indexOf(part) * 700;
    if (this === group) return new DOMRect(0, top - scrolled, 600, 600);
    const at = [...group.querySelectorAll("[data-node-row]")].indexOf(this);
    return at < 0 ? real.call(this) : new DOMRect(0, top + 26 + at * 124 - scrolled, 600, 100);
  });
  // The page scrolls by `scrollBy(0, down)` alone, so the mock reads the second argument.
  const scrollBy = spyOn(window, "scrollBy").mockImplementation(((
    _across: number,
    down: number
  ) => {
    scrolled += Number(down);
  }) as typeof window.scrollBy);
  // The heads of the groups the heading line names, as the line tells the page's rule for a row.
  publishHeadingHeads("[data-decisions-body] [data-group]");
  // In the page's frame, where an index line finds its group (`[data-issue-page]`).
  const { view } = drawPage(presetPath(KEY, "decisions"), true);
  try {
    const line = await indexLineOf(view, "yours");
    await user.click(line);
    await waitFor(() => expect(focusedRow()).toBe("ask-answered"));
    const groups = [...view.container.querySelectorAll<HTMLElement>("[data-group]")];
    const named = headingAt({
      count: groups.length,
      edge: band,
      height: lineHeight,
      idAt: (index) => groups[index]?.getAttribute("data-group") ?? undefined,
      topAt: (index) => groups[index]?.getBoundingClientRect().top ?? Number.POSITIVE_INFINITY,
    });
    expect(named?.id, "the heading line does not name the part the press brought to the top").toBe(
      "yours"
    );
    const top = view.container
      .querySelector<HTMLElement>('[data-group="yours"]')
      ?.getBoundingClientRect().top;
    expect(top, "the part's top is not at the view row's foot").toBe(band);
    expect(scrollBy).toHaveBeenCalled();
  } finally {
    publishHeadingHeads(undefined);
    scrollBy.mockRestore();
    boxes.mockRestore();
    root.style.removeProperty(IDENTITY_HEIGHT_PROPERTY);
    root.style.removeProperty(HEADING_LINE_HEIGHT_PROPERTY);
    root.style.removeProperty("scroll-padding-top");
    cleanup();
  }
});

// Check `c-contents-back`, row B7: Verification draws no facts of its rows in the panel, so its
// rows set no node the focus is on (`useSetFocusedNode`), and a press of a line of its index
// recorded the row at the column's top - the statement whose checks the reader stood among - where
// they had pressed a check's words: Back put the focus on the statement and moved the page 1,214
// px at 390 px on the preview. The page notes the row of the view the focus comes to
// (`focused-node.tsx`'s `useLastFocusedRow`), so the press records the check, which Back lands
// on. The cases draw the issue with its Verification document, whose checks serve the spec's
// statements r1 and r2, and one check that serves none, whose group the last line of the index
// names.

const VERIFICATION = presetPath(KEY, "verification");

/** The issue's Verification document, beside its spec and its decisions document. */
const VERIFICATION_DOCUMENT = artifact("artifact-verification", VERIFICATION_SLUG);

/** The issue with its Verification document too, in its role. */
function verifiedIssue(): IssueDetails {
  const issue = issueDetails();
  return {
    ...issue,
    artifacts: [...(issue.artifacts ?? []), VERIFICATION_DOCUMENT],
    verification_artifact_id: VERIFICATION_DOCUMENT.id,
  };
}

/** The check of the Verification document that serves no statement. */
const LOOSE_CHECK = "c-loose";

/** Answers the reads the Verification view is drawn from: the spec's statements r1 and r2, and
 *  the checks `serves` holds, by their block ids, each with the statements it serves, beside the
 *  check that serves none (`LOOSE_CHECK`). */
function answerVerificationReads(serves: Readonly<Record<string, readonly string[]>>): void {
  const checks: Readonly<Record<string, readonly string[]>> = { ...serves, [LOOSE_CHECK]: [] };
  const statements = ["r1", "r2"];
  spyOn(api, "getIssueCoverage").mockResolvedValue({
    gaps: [],
    has_plan: false,
    issue: KEY,
    requirements: statements.map((block) => ({
      block_id: block,
      checks: Object.values(checks).filter((served) => served.includes(block)).length,
      gaps: [],
      plan_tasks: 0,
      ref: specRef(block),
      text: `Statement ${block} stands on a row of its own.`,
    })),
    spec_artifact_id: "artifact-spec",
  });
  spyOn(api, "getArtifactBlocks").mockImplementation(async (id: string) =>
    id === "artifact-spec"
      ? statements.map((block) => typedBlock(block, "requirement"))
      : id === VERIFICATION_DOCUMENT.id
        ? Object.entries(checks).map(([block, served]) => typedBlock(block, "check", served))
        : []
  );
  spyOn(api, "getIssueResults").mockResolvedValue({
    checks: Object.keys(checks).map((block) => check({ block_id: block })),
    issue: KEY,
    verification_artifact_id: VERIFICATION_DOCUMENT.id,
  });
}

/** What Verification draws under `selector` inside its body, once it draws it. */
function verificationRow(view: RenderResult, selector: string): Promise<HTMLElement> {
  return waitFor(() => {
    const row = view.container.querySelector<HTMLElement>(`[data-verification-body] ${selector}`);
    expect(row, `Verification draws nothing under ${selector}`).not.toBeNull();
    return row as HTMLElement;
  });
}

/**
 * Lays the page out, which happy-dom does not: the page's watch of the reader's place sees the
 * row of node `place` alone on the screen, as it sees a statement whose checks the reader stands
 * among, and each element that matches a selector of `boxes` stands in its box, or the box its
 * function answers for it, every other one at the screen's top with no size. Answers what takes
 * both back.
 */
function layOut(
  place: string,
  boxes: readonly (readonly [string, DOMRect | ((element: HTMLElement) => DOMRect)])[]
): () => void {
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver = class {
    constructor(private readonly report: IntersectionObserverCallback) {}
    disconnect(): void {}
    observe(target: Element): void {
      if (target.getAttribute("data-node-id") !== place) return;
      this.report(
        [{ isIntersecting: true, target } as IntersectionObserverEntry],
        this as unknown as IntersectionObserver
      );
    }
    takeRecords(): IntersectionObserverEntry[] {
      return [];
    }
    unobserve(): void {}
  } as unknown as typeof IntersectionObserver;
  const placed = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const box = boxes.find(([selector]) => this.matches(selector))?.[1];
    if (typeof box !== "function") return box ?? new DOMRect(0, 0, 0, 0);
    return this instanceof HTMLElement ? box(this) : new DOMRect(0, 0, 0, 0);
  });
  return () => {
    placed.mockRestore();
    globalThis.IntersectionObserver = original;
  };
}

/**
 * Presses the last line of Verification's index, the checks that serve no statement, from 300 px
 * down the page, whose top is no place of the reader's, and holds that it writes the group's
 * address, whose first check takes the focus; then does what `atEntry` does there, where it is
 * given, and the browser's Back. `page` is drawn at Verification's own address.
 */
async function pressNoStatementAndBack(
  page: { held: Held; view: RenderResult },
  user: UserEvent,
  atEntry?: () => Promise<void>
): Promise<void> {
  window.scrollTo(0, 300);
  await user.click(await indexLineOf(page.view, NO_STATEMENT_GROUP));
  await waitFor(() => expect(page.held.address).toBe(`${VERIFICATION}#${NO_STATEMENT_GROUP}`));
  await waitFor(() =>
    expect(focusedRow(), "the press of the line put the focus on no check of the group").toBe(
      blockNodeId(VERIFICATION_SLUG, LOOSE_CHECK)
    )
  );
  await atEntry?.();
  await go(page.held, -1);
  expect(page.held.address, "Back did not come back to the address before the press").toBe(
    VERIFICATION
  );
}

// Here the reader's place is the statement, and the check stands on the screen. Forward lands on
// the group the line names, and Back again comes back to the check (row B8's Back, Forward and
// Back, in Verification).
test("after a press on a check's words in Verification, Back from a line of its index lands on the check, and so does Back again after Forward", async () => {
  answerVerificationReads({ c1: ["r1"] });
  const check1 = blockNodeId(VERIFICATION_SLUG, "c1");
  const checkRow = `[data-verification-check][data-node-id="${check1}"]`;
  const restore = layOut(blockNodeId(SPEC_SLUG, "r1"), [
    [`[data-verification-body] ${checkRow}`, new DOMRect(0, 300, 600, 100)],
  ]);
  const user = userEvent.setup();
  const page = drawPage(VERIFICATION, true, verifiedIssue());
  try {
    const row = await verificationRow(page.view, checkRow);
    const words = row.querySelector<HTMLElement>("[data-verification-check-words]");
    expect(words, "the check draws no words to press").not.toBeNull();
    await user.click(words as HTMLElement);
    await waitFor(() => expect(focusedRow(), "the press put no focus on the check").toBe(check1));
    await pressNoStatementAndBack(page, user);
    await rowTakesFocus(page.view, `[data-verification-body] ${checkRow}`, "Back");

    await go(page.held, 1);
    await waitFor(() =>
      expect(focusedRow(), "Forward").toBe(blockNodeId(VERIFICATION_SLUG, LOOSE_CHECK))
    );
    await go(page.held, -1);
    await rowTakesFocus(page.view, `[data-verification-body] ${checkRow}`, "Back again");
  } finally {
    window.scrollTo(0, 0);
    cleanup();
    restore();
  }
});

// A check that serves r1 and r2 is drawn whole under r1 and as one line under r2, each under the
// check's one node id. The reader pressed the line, on the screen, with the whole row 2,000 px
// above it: the press records the check, since a row of it stands on the screen, and Back lands on
// the line, the drawing that stands there, and not on the whole row. Read from the whole row
// alone, the press recorded r2, the reader's place; and a check drawn so was landed on nowhere.
test("Back from a line of Verification's index lands on the line of a check under a second statement that the reader pressed, and not on its whole row above the screen", async () => {
  answerVerificationReads({ "c-shared": ["r1", "r2"] });
  const shared = blockNodeId(VERIFICATION_SLUG, "c-shared");
  const line = `[data-verification-drawn-under][data-node-id="${shared}"]`;
  const whole = `[data-verification-check][data-node-id="${shared}"]`;
  const restore = layOut(blockNodeId(SPEC_SLUG, "r2"), [
    [`[data-verification-body] ${whole}`, new DOMRect(0, -2000, 600, 100)],
    [`[data-verification-body] ${line}`, new DOMRect(0, 300, 600, 24)],
  ]);
  const user = userEvent.setup();
  const page = drawPage(VERIFICATION, true, verifiedIssue());
  try {
    await verificationRow(page.view, whole);
    const pressed = await verificationRow(page.view, line);
    await user.click(pressed);
    await waitFor(() => expect(pressed, "the press put no focus on the line").toHaveFocus());
    await pressNoStatementAndBack(page, user);
    await rowTakesFocus(page.view, `[data-verification-body] ${line}`, "Back");
  } finally {
    window.scrollTo(0, 0);
    cleanup();
    restore();
  }
});

/** The layout and body-resize reports of a reader's return after a history move. */
interface ReadersReturnLayout {
  restore(): void;
  resized(): void;
}

/**
 * The reader's row stands below the row Forward focuses. Its focused body adds 88 px above the
 * reader. happy-dom lays nothing out and delivers no ResizeObserver reports, so this supplies
 * both, and the browser's scroll anchoring when that body closes with anchoring still on.
 */
function readersReturnLayout(had: string, above: string): ReadersReturnLayout {
  const original = globalThis.ResizeObserver;
  const observing = new Map<ResizeObserver, ResizeObserverCallback>();
  globalThis.ResizeObserver = class {
    constructor(private readonly report: ResizeObserverCallback) {}
    disconnect(): void {
      observing.delete(this as unknown as ResizeObserver);
    }
    observe(target: Element): void {
      if (target === document.body) observing.set(this as unknown as ResizeObserver, this.report);
    }
    unobserve(): void {}
  } as unknown as typeof ResizeObserver;
  let wasOpen = false;
  const box = (reader: boolean): DOMRect => {
    const open = document.querySelector(above)?.querySelector("[data-node-body]") != null;
    if (wasOpen && !open && document.documentElement.style.overflowAnchor !== "none") {
      // Native anchoring keeps a node below the closing body still, with no app scroll call.
      document.documentElement.scrollTop -= 88;
    }
    wasOpen = open;
    return new DOMRect(0, (reader ? 1000 + (open ? 88 : 0) : 800) - window.scrollY, 600, 100);
  };
  const restoreLayout = layOut(had, [
    [had, () => box(true)],
    [above, () => box(false)],
    ['[data-group="yours"]', () => new DOMRect(0, 750 - window.scrollY, 600, 600)],
  ]);
  return {
    restore(): void {
      restoreLayout();
      globalThis.ResizeObserver = original;
    },
    resized(): void {
      act(() => {
        // A layout precedes delivery. Ending an old hold may remove it from this collection.
        box(true);
        for (const [observer, report] of [...observing]) report([], observer);
      });
    },
  };
}

// B9: focus alone is not enough. The row Forward leaves focused above the reader must close
// before the landing reads the place it holds; neither its hold nor native anchoring may keep
// the reader lower by that old body's height on every Back.
test.each(["Decisions", "Conversation"] as const)(
  "%s: each Back after a press and Forward restores the reader's focus and screen position",
  async (kind) => {
    const decisions = kind === "Decisions";
    if (decisions) {
      spyOn(api, "listIssueAsks").mockResolvedValue([
        ...ASKED,
        {
          ...answeredAsk({ id: "ask-reader", created_at: "2026-10-09T00:00:00Z" }),
          last_reply: null,
        },
      ]);
    }
    const user = userEvent.setup();
    const before = decisions ? presetPath(KEY, "decisions") : CONVERSATION;
    const page = drawPage(before);
    let layout: ReadersReturnLayout | undefined;
    try {
      const line = decisions
        ? await indexLineOf(page.view, "yours")
        : await entryOf(page.view, "head-a");
      const yours = [
        ...page.view.container.querySelectorAll<HTMLElement>(
          '[data-group="yours"] [data-node-row]'
        ),
      ];
      if (decisions) expect(yours).toHaveLength(2);
      const above = decisions ? decisionsRowOf(yours[0]?.dataset.nodeId ?? "") : rowOf("head-a");
      const had = decisions ? decisionsRowOf(yours[1]?.dataset.nodeId ?? "") : rowOf("reply-b");
      layout = readersReturnLayout(had, above);
      const row = await waitFor(() => {
        const drawn = page.view.container.querySelector<HTMLElement>(had);
        expect(drawn).not.toBeNull();
        return drawn as HTMLElement;
      });
      await user.click(row);
      await rowTakesFocus(page.view, had, "the reader's press");
      window.scrollTo(0, 700);
      const stood = row.getBoundingClientRect().top;
      const scrolls = [window.scrollY, 0];
      let entry = 0;
      await user.click(line);
      await rowTakesFocus(page.view, above, "the Contents entry or index line");
      entry = 1;
      await afterFrameAndTasks();
      layout.resized();

      for (let back = 1; back <= 3; back += 1) {
        // MemoryRouter does not restore scroll: save and restore it as the browser does.
        scrolls[entry] = window.scrollY;
        entry = 0;
        await act(async () => {
          await page.held.navigate?.(-1);
          window.scrollTo(0, scrolls[entry] ?? 0);
        });
        await rowTakesFocus(page.view, had, `Back ${back}`);
        await afterFrameAndTasks();
        layout.resized();
        expect(row.getBoundingClientRect().top, `Back ${back} moved the reader's row`).toBe(stood);
        expect(
          page.view.container.querySelector(above)?.querySelector("[data-node-body]")
        ).toBeNull();
        if (back === 3) break;
        scrolls[entry] = window.scrollY;
        entry = 1;
        await act(async () => {
          await page.held.navigate?.(1);
          window.scrollTo(0, scrolls[entry] ?? 0);
        });
        await rowTakesFocus(page.view, above, "Forward");
        await afterFrameAndTasks();
        layout.resized();
        expect(
          page.view.container.querySelector(above)?.querySelector("[data-node-body]")
        ).not.toBeNull();
      }
    } finally {
      cleanup();
      layout?.restore();
      window.scrollTo(0, 0);
    }
  }
);

// Rows B10 to B13 at the unit's scale (the design's part 3.3; the architect's rulings,
// dispatch://INFRA-6968/comment/34642418-8cf1-488a-82f7-5cb18f5e8f18 and
// dispatch://INFRA-6968/comment/7417044e-4f0e-42e1-9153-03043005db6d): the entry a press leaves
// records the reader's row and where it stood on the screen, and Back puts it there again,
// whatever changed above it while the reader was at the entry. The browser puts the page back at
// the offset it had as the reader left the entry, which `travel` does by hand.

/** The outline's rows (`rowOf`), in the order the page draws them. */
const OUTLINE_ROWS = "[data-issue-body] [data-node-row]";

/** Where the outline's rows stand (`layOut`): each 200 px under the one before it, the first
 *  1,000 px down the page, and the row of node `grown.from` and each after it `grown.by` px
 *  further down, as rows another session wrote above them push them, less how far the page has
 *  scrolled. A row taken out of the page leaves its place to the rows after it. */
function outlineColumn(grown: {
  readonly by: number;
  readonly from: string;
}): (row: HTMLElement) => DOMRect {
  return (row) => {
    const rows = [...document.querySelectorAll<HTMLElement>(OUTLINE_ROWS)];
    const at = rows.indexOf(row);
    const from = rows.findIndex((one) => one.dataset.nodeId === grown.from);
    const top = 1000 + 200 * at + (from !== -1 && at >= from ? grown.by : 0);
    return new DOMRect(0, top - window.scrollY, 600, 100);
  };
}

/** The outline's row of node `id`, once the page draws it. */
function outlineRow(view: RenderResult, id: string): Promise<HTMLElement> {
  return waitFor(() => {
    const row = view.container.querySelector<HTMLElement>(rowOf(id));
    expect(row, `the outline draws no row of ${id}`).not.toBeNull();
    return row as HTMLElement;
  });
}

/** The browser's Back (-1) or Forward (1), which puts the page back at `top`, where it stood as
 *  the reader left the entry it comes to, as the browser keeps a page's scroll. */
function travel(held: Held, delta: number, top: number): Promise<void> {
  return act(async () => {
    await held.navigate?.(delta);
    window.scrollTo(0, top);
  });
}

/** The comments `ids` taken out of the comments' read while the reader is at the entry, and the
 *  page's read of them again, as a live update draws another session's delete. */
async function takeOut(
  page: { client: QueryClient; view: RenderResult },
  ids: readonly string[],
  comments = TWO_THREADS
): Promise<void> {
  spyOn(api, "listComments").mockResolvedValue(comments.filter(({ id }) => !ids.includes(id)));
  await act(async () => {
    await page.client.invalidateQueries();
  });
  for (const id of ids) {
    await waitFor(() =>
      expect(page.view.container.querySelector(rowOf(id)), `the page still draws ${id}`).toBeNull()
    );
  }
}

// Read from the offset the browser restores alone, Back left the row lower by what grew above it,
// or brought it to the column's top where that offset left it off the screen.
test.each([
  ["200 px written above it", 200],
  ["more than a screen written above it", 2_400],
  ["150 px taken away above it", -150],
] as const)(
  "Back gives the reader's row back at its top on the screen after %s at the entry, at each Back",
  async (_change, by) => {
    const user = userEvent.setup();
    const grown = { by: 0, from: "reply-b" };
    const restore = layOut("reply-b", [[OUTLINE_ROWS, outlineColumn(grown)]]);
    const page = drawPage(CONVERSATION);
    try {
      await rowTakesFocus(page.view, rowOf("head-a"), "the page's opening");
      await user.click(await outlineRow(page.view, "reply-b"));
      const had = await rowTakesFocus(page.view, rowOf("reply-b"), "the reader's press");
      window.scrollTo(0, had.getBoundingClientRect().top + window.scrollY - 600);
      const stood = had.getBoundingClientRect().top;
      let left = window.scrollY;
      await user.click(await entryOf(page.view, "head-a"));
      await rowTakesFocus(page.view, rowOf("head-a"), "the choice of the first thread's entry");
      for (let back = 1; back <= 2; back += 1) {
        grown.by += by;
        const away = window.scrollY;
        await travel(page.held, -1, left);
        const row = await rowTakesFocus(page.view, rowOf("reply-b"), `Back ${back}`);
        await afterFrameAndTasks();
        expect(row.getBoundingClientRect().top, `Back ${back} moved the reader's row`).toBe(stood);
        left = window.scrollY;
        await travel(page.held, 1, away);
        await rowTakesFocus(page.view, rowOf("head-a"), `Forward ${back}`);
      }
    } finally {
      window.scrollTo(0, 0);
      cleanup();
      restore();
    }
  }
);

// Ruling 1: after a Back, the place the reader leaves last is what the next Back gives back, kept
// in the entry itself behind the router's back, in the window's history, with the entry's key and
// what else it holds kept; a scroll that ends once the browser stands on the next entry writes
// nothing there, so Forward still lands on the entry the press wrote. The second thread stands
// 2,000 px under the first's reply, so a scroll takes the reader's row off the screen with the
// first thread's reply, the reader's place, at the column's top. Read from the record the press
// wrote alone, the second Back pulled the reader's row back.
test.each([
  ["a scroll that takes their row off the screen", "reply-a"],
  ["a press on another row", "head-b"],
] as const)(
  "after a Back, %s, then Forward and Back give back the place the reader left last, and Forward the entry's row",
  async (_moved, last) => {
    const user = userEvent.setup();
    const column = outlineColumn({ by: 2_000, from: "head-b" });
    const restore = layOut("reply-a", [[OUTLINE_ROWS, column]]);
    const page = drawPage(CONVERSATION, true, issueDetails(), { history: "window" });
    try {
      await rowTakesFocus(page.view, rowOf("head-a"), "the page's opening");
      await act(async () => {
        await page.held.navigate?.(CONVERSATION, { replace: true, state: { kept: "unrelated" } });
      });
      const had = await outlineRow(page.view, "reply-b");
      await user.click(had);
      await rowTakesFocus(page.view, rowOf("reply-b"), "the reader's press");
      const readerAt = had.getBoundingClientRect().top + window.scrollY - 600;
      window.scrollTo(0, readerAt);
      await user.click(await entryOf(page.view, "head-a"));
      await rowTakesFocus(page.view, rowOf("head-a"), "the choice of the first thread's entry");
      const away = window.scrollY;
      await travel(page.held, -1, readerAt);
      await rowTakesFocus(page.view, rowOf("reply-b"), "Back");
      const entryKey = page.held.key;
      const moved = await outlineRow(page.view, last);
      let lastAt = readerAt;
      if (last === "reply-a") {
        lastAt = moved.getBoundingClientRect().top + window.scrollY - 50;
        await act(async () => {
          window.dispatchEvent(new WheelEvent("wheel"));
          window.scrollTo(0, lastAt);
          window.dispatchEvent(new Event("scrollend"));
        });
      } else {
        await user.click(moved);
        await rowTakesFocus(page.view, rowOf(last), "the reader's press on another row");
        // The move of the focus is written once the page has rested after it.
        await waitFor(() =>
          expect(recordedRowOf(Reflect.get(window.history.state ?? {}, "usr"))?.readerRow).toBe(
            last
          )
        );
      }
      const top = moved.getBoundingClientRect().top;
      await act(async () => {
        await page.held.navigate?.(1);
        window.scrollTo(0, away);
        window.dispatchEvent(new Event("scrollend"));
      });
      await rowTakesFocus(page.view, rowOf("head-a"), "Forward");
      await travel(page.held, -1, lastAt);
      const landed = await rowTakesFocus(page.view, rowOf(last), "Back after Forward");
      await afterFrameAndTasks();
      expect(landed.getBoundingClientRect().top, "Back moved the place left last").toBe(top);
      expect(page.held.key, "keeping the place gave the entry another key").toBe(entryKey);
      expect(page.held.state, "keeping the place lost what the entry held").toMatchObject({
        kept: "unrelated",
      });
      await go(page.held, 1);
      await rowTakesFocus(page.view, rowOf("head-a"), "Forward again, to the entry's own row");
    } finally {
      window.scrollTo(0, 0);
      cleanup();
      restore();
      window.history.replaceState(null, "", "/");
    }
  }
);

// Ruling 2: the reader's row gone by Back leaves its place to the row now standing there, the
// next in the view's order, else the one before it, with the focus at the recorded top. Read
// from the record alone, Back left the focus on the entry's row, off the reader's place.
test.each([
  ["the row after it", "reply-a", "head-b"],
  ["the row before it, where none comes after", "reply-b", "head-b"],
] as const)(
  "Back after the reader's row was taken out at the entry lands %s at its top, with the focus",
  async (_which, had, lands) => {
    const user = userEvent.setup();
    const restore = layOut(had, [[OUTLINE_ROWS, outlineColumn({ by: 0, from: "" })]]);
    const page = drawPage(CONVERSATION);
    try {
      await rowTakesFocus(page.view, rowOf("head-a"), "the page's opening");
      const row = await outlineRow(page.view, had);
      await user.click(row);
      await rowTakesFocus(page.view, rowOf(had), "the reader's press");
      const readerAt = row.getBoundingClientRect().top + window.scrollY - 500;
      window.scrollTo(0, readerAt);
      await user.click(await entryOf(page.view, "head-a"));
      await rowTakesFocus(page.view, rowOf("head-a"), "the choice of the first thread's entry");
      await takeOut(page, [had]);
      await travel(page.held, -1, readerAt);
      const landed = await rowTakesFocus(page.view, rowOf(lands), "Back");
      await afterFrameAndTasks();
      expect(landed.getBoundingClientRect().top, `Back left ${lands} off the recorded top`).toBe(
        500
      );
    } finally {
      window.scrollTo(0, 0);
      cleanup();
      restore();
    }
  }
);

// Removing the row and more than four neighbours must not turn Back into an opening at the top.
// Keep the destination's row, but select the first surviving successor, or the nearest surviving
// predecessor when nothing follows, at the reader's recorded top.
test.each([
  ["successor", "thread-2", "thread-7", [2, 3, 4, 5, 6]],
  ["predecessor", "thread-7", "thread-2", [3, 4, 5, 6, 7, 8]],
] as const)(
  "Back crosses more than four deleted neighbours to the remaining %s",
  async (_direction, had, lands, removed) => {
    const comments = Array.from({ length: 8 }, (_, at) => readComment(`thread-${at + 1}`, at + 1));
    spyOn(api, "listComments").mockResolvedValue(comments);
    const user = userEvent.setup();
    const restore = layOut(had, [[OUTLINE_ROWS, outlineColumn({ by: 0, from: "" })]]);
    const page = drawPage(CONVERSATION);
    try {
      await rowTakesFocus(page.view, rowOf("thread-1"), "the page's opening");
      const row = await outlineRow(page.view, had);
      await user.click(row);
      await rowTakesFocus(page.view, rowOf(had), "the reader's press");
      const readerAt = row.getBoundingClientRect().top + window.scrollY - 500;
      window.scrollTo(0, readerAt);
      await user.click(await entryOf(page.view, "thread-1"));
      await rowTakesFocus(page.view, rowOf("thread-1"), "the destination entry");
      await takeOut(
        page,
        removed.map((at) => `thread-${at}`),
        comments
      );
      await travel(page.held, -1, readerAt);
      const landed = await rowTakesFocus(page.view, rowOf(lands), "Back across the deleted rows");
      await afterFrameAndTasks();
      expect(landed.getBoundingClientRect().top, "Back lost the recorded top").toBe(500);
    } finally {
      window.scrollTo(0, 0);
      cleanup();
      restore();
    }
  }
);

// Ruling 2, with no row of the view left: the column's top, and the view's opening focus, which
// is on no row. Read from the record alone, Back left the page where the browser put it.
test("Back after every row of the view was taken out at the entry puts the page at its top, the focus on no row", async () => {
  const user = userEvent.setup();
  const restore = layOut("reply-b", [[OUTLINE_ROWS, outlineColumn({ by: 0, from: "" })]]);
  // The entry's own comment is taken out too, which its own read then answers is gone.
  const gone = commentGone();
  const page = drawPage(CONVERSATION);
  try {
    await rowTakesFocus(page.view, rowOf("head-a"), "the page's opening");
    const row = await outlineRow(page.view, "reply-b");
    await user.click(row);
    await rowTakesFocus(page.view, rowOf("reply-b"), "the reader's press");
    const readerAt = row.getBoundingClientRect().top + window.scrollY - 500;
    window.scrollTo(0, readerAt);
    await user.click(await entryOf(page.view, "head-a"));
    await rowTakesFocus(page.view, rowOf("head-a"), "the choice of the first thread's entry");
    await takeOut(
      page,
      TWO_THREADS.map(({ id }) => id)
    );
    await travel(page.held, -1, readerAt);
    expect(
      page.view.container.querySelector(OUTLINE_ROWS),
      "the outline still draws a row"
    ).toBeNull();
    await waitFor(() => expect(window.scrollY, "Back left the page off its top").toBe(0));
    expect(focusedRow(), "Back left the focus on a row").toBeUndefined();
  } finally {
    window.scrollTo(0, 0);
    cleanup();
    restore();
    gone.mockRestore();
  }
});

// Verification draws a check under each statement it serves; the reader pressed its later
// drawing, with the earlier one on the screen above it. The press focuses the drawing pressed,
// and Back lands that drawing, by the group the entry records. Read from the record's node
// alone, Back took the first drawing whose top stood on the screen, the earlier one.
test("a press on the later drawing of a check focuses that drawing, and Back lands it, the earlier drawing on the screen above it", async () => {
  answerVerificationReads({ "c-shared": ["r1", "r2"] });
  const shared = blockNodeId(VERIFICATION_SLUG, "c-shared");
  const line = `[data-verification-drawn-under][data-node-id="${shared}"]`;
  const whole = `[data-verification-check][data-node-id="${shared}"]`;
  const restore = layOut(blockNodeId(SPEC_SLUG, "r1"), [
    [`[data-verification-body] ${whole}`, new DOMRect(0, 300, 600, 100)],
    [`[data-verification-body] ${line}`, new DOMRect(0, 500, 600, 24)],
  ]);
  const user = userEvent.setup();
  const page = drawPage(VERIFICATION, true, verifiedIssue());
  try {
    await verificationRow(page.view, whole);
    const pressed = await verificationRow(page.view, line);
    await user.click(pressed);
    await waitFor(() => expect(pressed, "the press focused another drawing").toHaveFocus());
    await pressNoStatementAndBack(page, user);
    const landed = await rowTakesFocus(page.view, `[data-verification-body] ${line}`, "Back");
    await afterFrameAndTasks();
    expect(landed.getBoundingClientRect().top).toBe(500);
  } finally {
    window.scrollTo(0, 0);
    cleanup();
    restore();
  }
});

/** Verification's rows (`layOut`), in the order the page draws them. */
const VERIFICATION_ROWS = "[data-verification-body] [data-node-row]";

/** Where Verification's rows stand (`layOut`): each 150 px under the one before it, the first
 *  200 px down the page, less how far the page has scrolled. A row taken out of the page leaves
 *  its place to the rows after it. */
function verificationColumn(row: HTMLElement): DOMRect {
  const rows = [...document.querySelectorAll<HTMLElement>(VERIFICATION_ROWS)];
  return new DOMRect(0, 200 + 150 * rows.indexOf(row) - window.scrollY, 600, 100);
}

// Ruling 2 for a check's later drawing: while the reader was at the entry, the check stopped
// serving r2, under which they had its line, and still serves r1, under which its whole row
// stands. The line is gone, so the row now standing at their place is the one after it in the
// view's order, the next check of r2, and Back lands it at the recorded top: the line stood 500
// px down the screen at the 300 px the press leaves the page at (`pressNoStatementAndBack`).
// Read by the check's node alone, the line still stood, and Back took the whole row under r1.
test("Back after the later drawing of a check was taken out at the entry lands the row after it at its top, and not the check's other drawing", async () => {
  const serves = { "c-shared": ["r1", "r2"], "c-next": ["r2"] };
  answerVerificationReads(serves);
  const r2 = blockNodeId(SPEC_SLUG, "r2");
  const shared = blockNodeId(VERIFICATION_SLUG, "c-shared");
  const next = blockNodeId(VERIFICATION_SLUG, "c-next");
  const line = `[data-verification-drawn-under][data-node-id="${shared}"]`;
  const whole = `[data-verification-check][data-node-id="${shared}"]`;
  const after = `[data-verification-check][data-node-id="${next}"]`;
  const restore = layOut(r2, [[VERIFICATION_ROWS, verificationColumn]]);
  const user = userEvent.setup();
  const page = drawPage(VERIFICATION, true, verifiedIssue());
  try {
    await verificationRow(page.view, whole);
    await verificationRow(page.view, after);
    const pressed = await verificationRow(page.view, line);
    const underR2 = [
      ...page.view.container.querySelectorAll<HTMLElement>(
        `[data-group="${r2}"] [data-verification-entry]`
      ),
    ].map((row) => row.dataset.nodeId);
    expect(underR2, "r2 draws its checks in another order").toEqual([shared, next]);
    await user.click(pressed);
    await waitFor(() => expect(pressed, "the press focused another drawing").toHaveFocus());
    await pressNoStatementAndBack(page, user, async () => {
      answerVerificationReads({ ...serves, "c-shared": ["r1"] });
      await act(async () => {
        await page.client.invalidateQueries();
      });
      await waitFor(() =>
        expect(
          page.view.container.querySelector(`[data-verification-body] ${line}`),
          "the page still draws the check under r2"
        ).toBeNull()
      );
      expect(
        page.view.container.querySelector(`[data-verification-body] ${whole}`),
        "the page no longer draws the check under r1"
      ).not.toBeNull();
    });
    const landed = await rowTakesFocus(page.view, `[data-verification-body] ${after}`, "Back");
    await afterFrameAndTasks();
    expect(landed.getBoundingClientRect().top, "Back left the row off the recorded top").toBe(500);
  } finally {
    window.scrollTo(0, 0);
    cleanup();
    restore();
  }
});

/** The window as happy-dom draws it, whose width every media query of the page is answered from. */
const testWindow = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

/** The Outline sheet (`contents-frame.tsx`'s `OutlineSheet`), drawn in the document's body. */
const OUTLINE_SHEET = '[data-testid="issue-outline-sheet"]';

/** Opens the Outline sheet by a press of the view row's Outline control, and answers it. */
async function openSheet(user: UserEvent): Promise<HTMLElement> {
  const control = await waitFor(() => {
    const found = document.querySelector<HTMLElement>("[data-outline-control]");
    expect(found, "the view row draws no Outline control").not.toBeNull();
    return found as HTMLElement;
  });
  await user.click(control);
  return await waitFor(() => {
    const sheet = document.querySelector<HTMLElement>(OUTLINE_SHEET);
    expect(sheet, "the Outline control opened no sheet").not.toBeNull();
    return sheet as HTMLElement;
  });
}

// Ruling 3: at 390 px Back closes the Outline sheet the reader opened at the entry before the row
// they had takes the focus, and opening it wrote no entry. Before it, the sheet stayed open and
// the row took the focus behind it.
test("at 390 px, Back with the Outline sheet open at the entry closes it before the reader's row takes the focus, and opening it wrote no entry", async () => {
  const width = testWindow.innerWidth;
  testWindow.happyDOM.setViewport({ width: 390 });
  const behind: string[] = [];
  const watch = (event: FocusEvent) => {
    const row = event.target instanceof Element ? event.target.closest("[data-node-row]") : null;
    if (row === null || row.closest(OUTLINE_SHEET) !== null) return;
    if (document.querySelector(OUTLINE_SHEET) !== null) {
      behind.push(row.getAttribute("data-node-id") ?? "");
    }
  };
  const user = userEvent.setup();
  const page = drawPage(CONVERSATION, false, issueDetails(), { viewRow: true });
  try {
    await rowTakesFocus(page.view, rowOf("head-a"), "the page's opening");
    await user.click(await outlineRow(page.view, "reply-b"));
    await rowTakesFocus(page.view, rowOf("reply-b"), "the reader's press");
    const sheet = await openSheet(user);
    const entry = await waitFor(() => {
      const found = sheet.querySelector<HTMLElement>('[data-contents-entry="head-a"]');
      expect(found, "the sheet draws no entry of the first thread").not.toBeNull();
      return found as HTMLElement;
    });
    await user.click(entry);
    await rowTakesFocus(page.view, rowOf("head-a"), "the choice of the first thread's entry");
    await waitFor(() => expect(document.querySelector(OUTLINE_SHEET)).toBeNull());
    const at = { address: page.held.address, key: page.held.key };
    await openSheet(user);
    expect(
      { address: page.held.address, key: page.held.key },
      "opening the sheet wrote an entry"
    ).toEqual(at);
    document.addEventListener("focusin", watch, true);
    await go(page.held, -1);
    await rowTakesFocus(page.view, rowOf("reply-b"), "Back with the sheet open");
    expect(document.querySelector(OUTLINE_SHEET), "Back left the sheet open").toBeNull();
    expect(behind, "Back focused a row behind the open sheet").toEqual([]);
  } finally {
    document.removeEventListener("focusin", watch, true);
    cleanup();
    testWindow.happyDOM.setViewport({ width });
  }
});

/** A native history traversal emits no reader act in the destination being left. Wait for its
 *  popstate inside act, then restore the browser's saved scroll before the landing's frame. */
async function nativeTravel(delta: -1 | 1, top: number): Promise<void> {
  await act(async () => {
    const arrived = Promise.withResolvers<void>();
    window.addEventListener("popstate", () => arrived.resolve(), { once: true });
    if (delta === -1) window.history.back();
    else window.history.forward();
    await arrived.promise;
    window.scrollTo(0, top);
  });
}

/** What the browser entry holds now, including writes that deliberately do not redraw the router. */
function browserRecord(): ReaderRow | undefined {
  return recordedRowOf(Reflect.get(window.history.state ?? {}, "usr"));
}

test("a Spec destination records its complete landed place before native Back, so Forward restores it after growth above the statement", async () => {
  answerSpecReads();
  const user = userEvent.setup();
  const grown = { by: 0 };
  const restore = readerColumn("[data-spec-body] [data-node-row]", grown);
  const page = drawPage(SPEC, false, issueDetails(), { history: "window" });
  const second = blockNodeId(SPEC_SLUG, "r2");
  const selector = `[data-spec-body] [data-node-id="${second}"][role="treeitem"]`;
  try {
    await rowTakesFocus(page.view, '[data-spec-body] [role="treeitem"]', "the opening");
    expect(Reflect.get(window.history.state ?? {}, "key")).toBeUndefined();
    expect(browserRecord()).toBeUndefined();
    window.scrollTo(0, 1000 - 332);
    const left = window.scrollY;
    await user.click(await indexLineOf(page.view, second));
    const row = await rowTakesFocus(page.view, selector, "the new destination");
    await afterFrameAndTasks();
    const destination = { ...window.history.state };
    const place = browserRecord()?.readerPlace;
    expect(browserRecord()?.readerRow).toBe(second);
    expect(place).toBeDefined();
    if (place === undefined) throw new Error("the Spec destination recorded no landed place");
    expect(place).toEqual({
      at: 1,
      drawings: STATEMENTS.map((block) => ({ id: blockNodeId(SPEC_SLUG, block) })),
      top: row.getBoundingClientRect().top,
    });
    expect(destination.key).toBe(page.held.key);
    const away = window.scrollY;
    await nativeTravel(-1, left);
    await rowTakesFocus(
      page.view,
      `[data-spec-body] [data-node-id="${blockNodeId(SPEC_SLUG, "r1")}"]`,
      "native Back without acting on the destination"
    );
    expect(recordedRowOf(page.held.state)?.readerPlace).toMatchObject({ at: 0, top: 332 });
    expect(window.history.state.key).toBe(page.held.key);
    grown.by = 2400;
    await nativeTravel(1, away);
    const landed = await rowTakesFocus(page.view, selector, "native Forward after growth");
    await afterFrameAndTasks();
    expect(landed.getBoundingClientRect().top).toBe(place.top);
    expect(window.history.state.key).toBe(destination.key);
    expect(window.history.state.idx).toBe(destination.idx);
  } finally {
    cleanup();
    restore();
    window.scrollTo(0, 0);
    window.history.replaceState(null, "", "/");
  }
});

test("Forward to an emptied Decisions part restores its standing replacement at the destination's landed top", async () => {
  spyOn(api, "listIssueAsks").mockResolvedValue([...ASKED]);
  const user = userEvent.setup();
  const grown = { by: 0 };
  const restore = readerColumn("[data-decisions-body] [data-node-row]", grown);
  const before = presetPath(KEY, "decisions");
  const page = drawPage(before, false, issueDetails(), { history: "window" });
  try {
    await rowTakesFocus(page.view, decisionsRowOf("ask-open"), "the opening");
    window.scrollTo(0, 1000 - 332);
    const left = window.scrollY;
    await user.click(await indexLineOf(page.view, "yours"));
    await rowTakesFocus(page.view, decisionsRowOf("ask-answered"), "the part's landing");
    await afterFrameAndTasks();
    const placed = browserRecord();
    expect(placed?.readerRow).toBe("ask-answered");
    expect(placed?.readerPlace).toBeDefined();
    if (placed?.readerPlace === undefined) {
      throw new Error("the Decisions destination recorded no landed place");
    }
    expect(placed?.readerPlace?.drawings).toEqual([
      { group: "open_questions", id: "ask-open" },
      { group: "yours", id: "ask-answered" },
    ]);
    const away = window.scrollY;
    await nativeTravel(-1, left);
    await rowTakesFocus(page.view, decisionsRowOf("ask-open"), "Back");
    spyOn(api, "listIssueAsks").mockResolvedValue([ASKED[0]]);
    await act(async () => {
      await page.client.invalidateQueries();
    });
    await waitFor(() =>
      expect(page.view.container.querySelector(decisionsRowOf("ask-answered"))).toBeNull()
    );
    await nativeTravel(1, away);
    const row = await rowTakesFocus(
      page.view,
      decisionsRowOf("ask-open"),
      "the standing replacement"
    );
    await afterFrameAndTasks();
    expect(page.held.address).toBe(`${before}#part-yours`);
    expect(row.getBoundingClientRect().top).toBe(placed.readerPlace.top);
  } finally {
    cleanup();
    restore();
    window.scrollTo(0, 0);
    window.history.replaceState(null, "", "/");
  }
});

// The observer can still name the pre-scroll row at scrollend, or publish the new place only
// after scrollend has cleared the rest timer. The focus stays on the row scrolled off screen.
test.each([
  ["a published place now off screen", "r1"],
  ["a place published after scrollend", "r3"],
] as const)(
  "a scroll with %s keeps the row at the column's top in the entry",
  async (_case, published) => {
    answerSpecReads();
    const intersections = installIntersectionObserver();
    const restore = readerColumn("[data-spec-body] [data-node-row]", { by: 0 });
    const root = document.documentElement;
    const band = root.style.getPropertyValue(IDENTITY_HEIGHT_PROPERTY);
    root.style.setProperty(IDENTITY_HEIGHT_PROPERTY, "94px");
    const page = drawPage(SPEC, true, issueDetails(), {
      history: "window",
      initialState: { idx: 0, key: "scrolled-reader-entry", usr: { kept: "unrelated" } },
    });
    try {
      const first = await rowTakesFocus(
        page.view,
        '[data-spec-body] [role="treeitem"]',
        "the opening"
      );
      const secondId = blockNodeId(SPEC_SLUG, "r2");
      const second = page.view.container.querySelector<HTMLElement>(
        `[data-spec-body] [data-node-id="${secondId}"]`
      );
      const thirdId = blockNodeId(SPEC_SLUG, "r3");
      const third = page.view.container.querySelector<HTMLElement>(
        `[data-spec-body] [data-node-id="${thirdId}"]`
      );
      expect(second).not.toBeNull();
      expect(third).not.toBeNull();
      if (second === null || third === null) throw new Error("Spec drew no second or third row");
      await afterFrameAndTasks();
      await waitFor(() => {
        expect(intersections.observed()).toContain(first);
        expect(intersections.observed()).toContain(second);
        expect(intersections.observed()).toContain(third);
      });
      act(() => intersections.show(first));
      expect(readerPlaceNode()).toBe(blockNodeId(SPEC_SLUG, "r1"));
      expect(browserRecord(), "the place wrote before the reader acted").toBeUndefined();

      act(() => {
        window.dispatchEvent(new WheelEvent("wheel"));
        window.scrollTo(0, 1027);
        if (published === "r3") {
          intersections.hide(first);
          intersections.show(third);
        }
        window.dispatchEvent(new Event("scrollend"));
      });
      expect(first, "the scroll moved the focus").toHaveFocus();
      expect(first.getBoundingClientRect().bottom).toBeLessThanOrEqual(94);
      expect(second.getBoundingClientRect().top).toBe(73);
      expect(readerPlaceNode()).toBe(blockNodeId(SPEC_SLUG, published));
      if (published === "r3") {
        expect(browserRecord()).toMatchObject({
          readerPlace: { at: 2, top: 173 },
          readerRow: thirdId,
        });
        act(() => intersections.show(second));
        expect(readerPlaceNode()).toBe(secondId);
        expect(browserRecord()?.readerRow, "the place wrote before its rest delay").toBe(thirdId);
      }
      await waitFor(() =>
        expect(browserRecord()).toMatchObject({
          readerPlace: { at: 1, top: 73 },
          readerRow: secondId,
          readerTop: false,
        })
      );
      expect(window.history.state).toMatchObject({
        idx: 0,
        key: "scrolled-reader-entry",
        usr: { kept: "unrelated" },
      });
    } finally {
      cleanup();
      intersections.restore();
      restore();
      root.style.setProperty(IDENTITY_HEIGHT_PROPERTY, band);
      window.scrollTo(0, 0);
      window.history.replaceState(null, "", "/");
    }
  }
);

test("a keyed entry without a place stays untouched until a reader act, then keeps its row and top without changing key or idx", async () => {
  answerSpecReads();
  const grown = { by: 0 };
  const restore = readerColumn("[data-spec-body] [data-node-row]", grown);
  const page = drawPage(SPEC, false, issueDetails(), {
    history: "window",
    initialState: { idx: 0, key: "cold-reader-entry", usr: { kept: "cold" } },
  });
  try {
    await rowTakesFocus(page.view, '[data-spec-body] [role="treeitem"]', "the opening");
    expect(browserRecord()).toBeUndefined();
    const second = blockNodeId(SPEC_SLUG, "r2");
    const row = page.view.container.querySelector<HTMLElement>(
      `[data-spec-body] [data-node-id="${second}"]`
    );
    expect(row).not.toBeNull();
    act(() => {
      row?.focus();
      window.dispatchEvent(new WheelEvent("wheel"));
      window.scrollTo(0, 1100 - 332);
      window.dispatchEvent(new Event("scrollend"));
    });
    expect(browserRecord()).toMatchObject({
      readerPlace: { at: 1, top: 332 },
      readerRow: second,
      readerTop: false,
    });
    expect(window.history.state).toMatchObject({
      idx: 0,
      key: "cold-reader-entry",
      usr: { kept: "cold" },
    });
  } finally {
    cleanup();
    restore();
    window.scrollTo(0, 0);
    window.history.replaceState(null, "", "/");
  }
});

test("a view-to-view statement link records the outgoing row and top before opening Verification", async () => {
  answerVerificationReads({ c1: ["r2"] });
  const user = userEvent.setup();
  const grown = { by: 0 };
  const restore = readerColumn("[data-spec-body] [data-node-row]", grown);
  const page = drawPage(SPEC, false, verifiedIssue());
  const id = blockNodeId(SPEC_SLUG, "r2");
  try {
    const row = await waitFor(() => {
      const found = page.view.container.querySelector<HTMLElement>(
        `[data-spec-body] [data-node-id="${id}"]`
      );
      expect(found).not.toBeNull();
      return found as HTMLElement;
    });
    act(() => row.focus());
    window.scrollTo(0, 1100 - 332);
    const link = row.querySelector<HTMLElement>("[data-spec-checks]");
    expect(link).not.toBeNull();
    await user.click(link as HTMLElement);
    expect(page.held.address).toBe(`${VERIFICATION}#b-r2`);
    await go(page.held, -1);
    expect(recordedRowOf(page.held.state)).toMatchObject({
      readerPlace: { at: 1, top: 332 },
      readerRow: id,
      readerTop: false,
    });
  } finally {
    cleanup();
    restore();
    window.scrollTo(0, 0);
  }
});

test.each([true, false])(
  "a pending recorded landing replaces quiet stage focus only when quiet is %s",
  async (quiet) => {
    const view = drawReaderNavigation(null);
    const tree = view.getByRole("tree");
    const opening = document.createElement("button");
    tree.prepend(opening);
    const held: { current: AbortController | undefined } = { current: undefined };
    try {
      act(() => {
        landOnReadersRow(
          tree,
          {
            readerPlace: { at: 0, drawings: [{ id: "reader-row" }], top: 332 },
            readerRow: "reader-row",
          },
          held
        );
        focusAsOpening(opening, { quiet });
      });
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(quiet ? view.getByRole("treeitem") : opening);
    } finally {
      held.current?.abort();
      view.restore();
    }
  }
);

test.each([
  { ctrlKey: true },
  { metaKey: true },
  { shiftKey: true },
  { altKey: true },
  { button: 1 },
  { prevented: true },
])("a view link leaves non-plain or handled clicks alone: %j", async (click) => {
  const view = drawReaderNavigation(
    <IssueLink
      onClick={(event) => {
        if ("prevented" in click) event.preventDefault();
      }}
      to={SPEC}
    >
      Spec link
    </IssueLink>
  );
  const initial = view.held.key;
  // Stop the browser's own default after React's handlers have decided to leave it alone.
  const browser = (event: Event) => event.preventDefault();
  document.addEventListener("click", browser);
  try {
    act(() => fireEvent.click(view.getByRole("link", { name: "Spec link" }), click));
    expect(view.held.key).toBe(initial);
    expect(view.held.state).toEqual({ kept: true });
  } finally {
    document.removeEventListener("click", browser);
    view.restore();
  }
});

test("a view link to the current address replaces it instead of adding a Back entry", async () => {
  const address = presetPath(KEY, "decisions");
  const view = drawReaderNavigation(<IssueLink to={address}>This view</IssueLink>);
  try {
    await userEvent.click(view.getByRole("link", { name: "This view" }));
    const key = view.held.key;
    await act(async () => {
      await view.held.navigate?.(-1);
    });
    expect(view.held.key).toBe(key);
    expect(view.held.address).toBe(address);
  } finally {
    view.restore();
  }
});
