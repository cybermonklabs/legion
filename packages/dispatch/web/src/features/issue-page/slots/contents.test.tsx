import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import {
  createPath,
  MemoryRouter,
  type NavigateFunction,
  useLocation,
  useNavigate,
  useNavigationType,
} from "react-router-dom";
import { afterFrameAndTasks } from "../../../__tests__/frames";
import { api } from "../../../api/client";
import type { ArtifactBlock, IssueAskRow, IssueDetails } from "../../../api/types";
import { KEY } from "../../decision-card/decision-fixture";
import { answeredAsk } from "../../inbox/ask-card-fixture";
import { buildIssuePath, parseIssuePath } from "../../refs/page-routes";
import { useKeymapScope } from "../../shell/keymap";
import { useWatchReaderPlace } from "../current-point";
import { artifact, issueDetails, SPEC_SLUG, specRef } from "../decisions-filter/decisions-fixtures";
import { headingAt } from "../heading-line";
import {
  HEADING_LINE_HEIGHT_PROPERTY,
  IDENTITY_HEIGHT_PROPERTY,
  publishHeadingHeads,
} from "../identity-block";
import { presetPath } from "../issue-address";
import { TWO_THREADS } from "../outline-fixtures";
import { blockNodeId } from "../statement-rules";
import { NO_STATEMENT_GROUP } from "../verification-filter/no-statement-group";
import { check, VERIFICATION_SLUG } from "../verification-filter/verification-fixtures";
import { ContentsSlot } from "./contents";
import { ProvidersSlot } from "./providers";
import { StageSlot } from "./stage";
import { AppProviders, focusedRow, rowTakesFocus, stubReads } from "./stage-fixtures";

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

/** What the router holds as the page draws: the address, the move that made it by the router's
 *  word for it ("PUSH", "REPLACE", "POP"), and the call that moves it, as the browser's Back and
 *  Forward do. */
interface Held {
  address?: string;
  move?: string;
  navigate?: NavigateFunction;
}

/** The page's stage and its Contents slot at the address the router holds, under the page's own
 *  providers and in the issue's keymap scope, as the page's root draws them: the route read from
 *  the address at every render. With `watchesPlace`, in the page's frame and its content column,
 *  with the watch of the reader's place the view row's slot keeps (`useWatchReaderPlace`). */
function AddressedPage({
  held,
  issue,
  watchesPlace = false,
}: {
  held: Held;
  issue: IssueDetails;
  watchesPlace?: boolean;
}): ReactNode {
  const location = useLocation();
  held.address = createPath(location);
  held.move = useNavigationType();
  held.navigate = useNavigate();
  useKeymapScope("issue");
  const route = parseIssuePath(location.pathname, location.search);
  if (route === undefined) throw new Error(`${location.pathname} names no route`);
  const page = (
    <ProvidersSlot issue={issue} route={route}>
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

/** The page of `issue` (`issueDetails()` where none is given) at `address`, and what its router
 *  holds. */
function drawPage(
  address: string,
  watchesPlace = false,
  issue: IssueDetails = issueDetails()
): { held: Held; view: RenderResult } {
  const held: Held = {};
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[address]}>
      <AppProviders client={client}>
        <AddressedPage held={held} issue={issue} watchesPlace={watchesPlace} />
      </AppProviders>
    </MemoryRouter>
  );
  return { held, view };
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
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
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
  // The first thread's row stands 2,000 px above the screen.
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return this.matches(rowOf("head-a").replace("[data-issue-body] ", ""))
      ? new DOMRect(0, -2000, 300, 100)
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
  // On `HTMLElement.prototype`, where the file's other cases spy too: a spy of theirs that is
  // restored leaves the method as an own property of that prototype, which shadows a spy set on
  // `Element.prototype`, so the case held in one order of the file and not in another.
  const real = HTMLElement.prototype.getBoundingClientRect;
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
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
// px at 390 px on the preview. The view notes the row the focus comes to
// (`useNoteLastFocusedNodeId`), so the press records the check, which Back lands on. The cases
// draw the issue with its Verification document, whose checks serve the spec's statements r1 and
// r2, and one check that serves none, whose group the last line of the index names.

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
 * among, and each element that matches a selector of `boxes` stands in its box, every other one at
 * the screen's top with no size. Answers what takes both back.
 */
function layOut(
  place: string,
  boxes: readonly (readonly [string, DOMRect | (() => DOMRect)])[]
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
  const placed = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    const box = boxes.find(([selector]) => this.matches(selector))?.[1];
    return typeof box === "function" ? box() : (box ?? new DOMRect(0, 0, 0, 0));
  });
  return () => {
    placed.mockRestore();
    globalThis.IntersectionObserver = original;
  };
}

/**
 * Presses the last line of Verification's index, the checks that serve no statement, from 300 px
 * down the page, whose top is no place of the reader's, and holds that it writes the group's
 * address, whose first check takes the focus; then the browser's Back. `page` is drawn at
 * Verification's own address.
 */
async function pressNoStatementAndBack(
  page: { held: Held; view: RenderResult },
  user: UserEvent
): Promise<void> {
  window.scrollTo(0, 300);
  await user.click(await indexLineOf(page.view, NO_STATEMENT_GROUP));
  await waitFor(() => expect(page.held.address).toBe(`${VERIFICATION}#${NO_STATEMENT_GROUP}`));
  await waitFor(() =>
    expect(focusedRow(), "the press of the line put the focus on no check of the group").toBe(
      blockNodeId(VERIFICATION_SLUG, LOOSE_CHECK)
    )
  );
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
