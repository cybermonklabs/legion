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
import type { IssueDetails } from "../../../api/types";
import { KEY } from "../../decision-card/decision-fixture";
import { buildIssuePath, parseIssuePath } from "../../refs/page-routes";
import { useKeymapScope } from "../../shell/keymap";
import { useWatchReaderPlace } from "../current-point";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import { TWO_THREADS } from "../outline-fixtures";
import { ContentsSlot } from "./contents";
import { ProvidersSlot } from "./providers";
import { StageSlot } from "./stage";
import { AppProviders, rowTakesFocus, stubReads } from "./stage-fixtures";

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

/** The page at `address`, and what its router holds. */
function drawPage(address: string, watchesPlace = false): { held: Held; view: RenderResult } {
  const held: Held = {};
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[address]}>
      <AppProviders client={client}>
        <AddressedPage held={held} issue={issueDetails()} watchesPlace={watchesPlace} />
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
