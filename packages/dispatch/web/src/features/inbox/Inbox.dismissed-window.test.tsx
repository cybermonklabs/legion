import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the roving-focus case dispatches a keydown in the same act as the blur.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef } from "react";
import { MemoryRouter } from "react-router-dom";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { rest, travel } from "../../__tests__/inbox-send-fixture";
import { watchMoves } from "../../__tests__/laid-out-rows";
import { endWindowScroll } from "../../__tests__/scroll-box";
import { answerInboxDismisses } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { dismissedThreadsQuery } from "../../api/queries";
import type { MyReplyRow } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { DIALOG_SCOPE } from "../shell/keymap";
import { replyRow } from "../threads/replies-fixture";
import { Inbox } from "./Inbox";
import { installInboxApiMocks, mockCommentThreadReads, threadsAnswer } from "./inbox-fixture";
import {
  address,
  markOf,
  mockIssueReads,
  RouteProbe,
  rowIds,
  selectedIds,
  setInboxViewport,
  shortRow,
  widenToReadingPane,
} from "./inbox-page-fixture";
import {
  DISMISSED_BOX_PX,
  DISMISSED_GAP_PX,
  DISMISSED_STRIDE_PX,
  layDismissedRows,
} from "./inbox-window-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});
installInboxApiMocks();

function dismissedThreads(count: number, from = 1): MyReplyRow[] {
  return Array.from({ length: count }, (_, index) =>
    replyRow(`d${from + index}`, {
      dismissed_at: new Date(Date.UTC(2026, 9, 12, 2) - (from + index) * 1000).toISOString(),
      unread: false,
      unread_count: 0,
    })
  );
}

function dismissedId(n: number): string {
  return `reply:d${n}`;
}

async function scrollDismissed(scroller: HTMLElement | Window, top: number): Promise<void> {
  act(() => {
    if (scroller instanceof HTMLElement) scroller.scrollTop = top;
    else scroller.scrollTo({ top });
    scroller.dispatchEvent(new Event("scroll"));
  });
  await endWindowScroll();
}

function DismissedDrawer() {
  const box = useRef<HTMLElement>(null);
  return (
    <aside aria-label="Inbox" aria-modal="true" data-testid="inbox-drawer" ref={box} role="dialog">
      <Inbox filter={{ show: "done" }} keymapScope={DIALOG_SCOPE} pane={false} scroller={box} />
    </aside>
  );
}

function openDismissed(
  pages: () => readonly (readonly MyReplyRow[])[],
  where: "page" | "narrow page" | "phone page" | "drawer" = "page"
) {
  const pageScroll = where === "narrow page" || where === "phone page";
  const restoreViewport = pageScroll
    ? setInboxViewport({ height: DISMISSED_BOX_PX, width: where === "phone page" ? 390 : 1000 })
    : where === "page"
      ? widenToReadingPane()
      : undefined;
  const pageTop = window.scrollY;
  if (pageScroll) window.scrollTo({ top: 0 });
  const boxId = where === "drawer" ? "inbox-drawer" : "inbox-list";
  const restoreLayout = layDismissedRows(boxId, pageScroll);
  const listReplies = spyOn(api, "listMyReplies").mockImplementation(async ({ state, cursor }) => {
    if (state !== "dismissed") return threadsAnswer([]);
    const index = cursor === undefined ? 0 : Number(cursor.replace("page-", ""));
    const held = pages();
    const answer = threadsAnswer(held[index] ?? []);
    return index + 1 < held.length ? { ...answer, next_cursor: `page-${index + 1}` } : answer;
  });
  const reads = [
    spyOn(api, "getInbox").mockResolvedValue([]),
    mockIssueReads(),
    mockCommentThreadReads([]),
  ];
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter initialEntries={[where === "drawer" ? "/agents" : "/?show=dismissed"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <RouteProbe />
          <main>{where === "drawer" ? <DismissedDrawer /> : <Inbox />}</main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    box: () => screen.getByTestId(boxId),
    client,
    cursors: () =>
      listReplies.mock.calls.flatMap(([query]) =>
        query?.state === "dismissed" && query.cursor !== undefined ? [query.cursor] : []
      ),
    close: () => {
      view.unmount();
      client.clear();
      listReplies.mockRestore();
      for (const read of reads) read.mockRestore();
      restoreLayout();
      if (pageScroll) window.scrollTo({ top: pageTop });
      restoreViewport?.();
    },
  };
}

describe("the Dismissed window", () => {
  test.each(["page", "narrow page", "phone page"] as const)(
    "%s: Select all redraws an undrawn last mark wholly clear of the bar that stays",
    async (where) => {
      // At 1000 px, below the split width, the narrow page is the phone layout as well.
      const phone = where !== "page";
      const view = openDismissed(() => [dismissedThreads(80)], where);
      const user = userEvent.setup();
      try {
        await waitFor(() => expect(rowIds()).toContain(dismissedId(1)));
        const box = view.box();
        const scroller = where === "page" ? box : window;
        const marked = dismissedId(41);
        // Measure each screen passed on the way down, so the redraw lands against measured rows
        // rather than the window's estimates for rows it has never drawn.
        for (const passed of [8, 16, 24, 32]) {
          await scrollDismissed(scroller, passed * DISMISSED_STRIDE_PX);
        }
        await scrollDismissed(scroller, 40 * DISMISSED_STRIDE_PX - 400);
        await user.click(markOf(marked));
        await screen.findByText("1 selected");
        expect(markOf(marked)).toBeChecked();
        const bar = screen.getByRole("toolbar", { name: "Selected rows" });
        // The phone bar extends below the page's header clearance, as a wrapped bar does.
        bar.getBoundingClientRect = () =>
          phone ? new DOMRect(0, 56, 800, 450) : new DOMRect(0, DISMISSED_BOX_PX - 60, 800, 60);
        await scrollDismissed(scroller, 0);
        expect(rowIds()).not.toContain(marked);
        if (phone) {
          await user.click(within(bar).getByRole("button", { name: "More selection actions" }));
        }

        const selectAll = screen.getByRole("button", { name: "Select all" });
        act(() => selectAll.focus());
        await user.keyboard("{Enter}");
        await waitFor(() =>
          expect(
            scroller instanceof HTMLElement ? scroller.scrollTop : scroller.scrollY
          ).toBeGreaterThan(0)
        );
        // happy-dom does not deliver the scroll event for the window's drawing request.
        await scrollDismissed(
          scroller,
          scroller instanceof HTMLElement ? scroller.scrollTop : scroller.scrollY
        );
        await waitFor(() => expect(markOf(marked)).toHaveFocus());
        // Include the landing's microtask and the anchor's next pass in the final reading.
        await afterFrameAndTasks();
        expect(markOf(marked)).toHaveFocus();
        expect(markOf(marked)).toBeChecked();
        expect(within(bar).getByText("Every row selected")).toBeInTheDocument();
        expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBe(bar);
        expect(screen.queryByRole("button", { name: "Select all" })).not.toBeInTheDocument();
        const mark = markOf(marked).getBoundingClientRect();
        expect(mark.top).toBeGreaterThanOrEqual(0);
        if (phone) expect(mark.top).toBeGreaterThanOrEqual(bar.getBoundingClientRect().bottom);
        else expect(mark.bottom).toBeLessThanOrEqual(bar.getBoundingClientRect().top);
      } finally {
        view.close();
      }
    }
  );

  test("a focused row the person scrolls out of the window is no loss: it goes, and the focus moves nowhere and nothing scrolls", async () => {
    const view = openDismissed(() => [dismissedThreads(60)]);
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(5)));
      expect(rowIds().length).toBeLessThan(60);
      const box = view.box();
      act(() => markOf(dismissedId(5)).focus());
      const moves = watchMoves();
      try {
        const top = 40 * DISMISSED_STRIDE_PX;
        await scrollDismissed(box, top);
        await afterFrameAndTasks();
        expect(rowIds()).not.toContain(dismissedId(5));
        expect(document.activeElement).toBe(document.body);
        expect(box.scrollTop).toBe(top);
        expect(moves.focused).toEqual([]);
        expect(moves.scrolled).toEqual([]);
      } finally {
        moves.restore();
      }
    } finally {
      view.close();
    }
  });

  test("in the drawer, a focused row scrolled out of the window leaves the focus on the drawer itself, with no scroll", async () => {
    const view = openDismissed(() => [dismissedThreads(60)], "drawer");
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(5)));
      expect(rowIds().length).toBeLessThan(60);
      const box = view.box();
      act(() => markOf(dismissedId(5)).focus());
      const moves = watchMoves();
      try {
        const top = 40 * DISMISSED_STRIDE_PX;
        await scrollDismissed(box, top);
        await afterFrameAndTasks();
        expect(rowIds()).not.toContain(dismissedId(5));
        expect(document.activeElement).toBe(box);
        expect(box.scrollTop).toBe(top);
        expect(moves.focused).toEqual([{ options: { preventScroll: true }, target: box }]);
        expect(moves.scrolled).toEqual([]);
      } finally {
        moves.restore();
      }
    } finally {
      view.close();
    }
  });

  test.each([
    { delta: 1, key: "j", where: "narrow page" },
    { delta: -1, key: "k", where: "drawer" },
  ] as const)("$where: $key steps from a windowed-out row", async ({ delta, key, where }) => {
    const view = openDismissed(() => [dismissedThreads(80)], where);
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(1)));
      expect(selectedIds()).toEqual([]);
      const box = view.box();
      const scroller = where === "drawer" ? box : window;
      const origin = dismissedId(25);
      const target = dismissedId(25 + delta);
      await scrollDismissed(scroller, 22 * DISMISSED_STRIDE_PX);
      const mark = markOf(origin);
      act(() => mark.focus());
      expect(mark).toHaveFocus();

      const away = 68 * DISMISSED_STRIDE_PX;
      await scrollDismissed(scroller, away);
      expect(rowIds()).not.toContain(origin);
      expect(rowIds()).not.toContain(target);
      expect(document.activeElement).toBe(where === "drawer" ? box : document.body);
      expect(scroller instanceof HTMLElement ? scroller.scrollTop : scroller.scrollY).toBe(away);

      await user.keyboard(key);
      const requested = scroller instanceof HTMLElement ? scroller.scrollTop : scroller.scrollY;
      expect(requested).toBeLessThan(away);
      // happy-dom does not deliver the scroll event for the key's scroll request.
      await scrollDismissed(scroller, requested);
      expect(shortRow(target)).toHaveFocus();
      expect(selectedIds()).toEqual([]);
    } finally {
      view.close();
    }
  });

  test.each([
    "another control takes focus and blurs",
    "the origin leaves the loaded rows and returns",
    "the focused control blurs before scrolling",
  ] as const)("Dismissed roving starts at the first row when %s", async (change) => {
    const loaded = dismissedThreads(80);
    let held = loaded;
    const view = openDismissed(() => [held], "narrow page");
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(1)));
      await scrollDismissed(window, 22 * DISMISSED_STRIDE_PX);
      const mark = markOf(dismissedId(25));
      act(() => mark.focus());
      expect(mark).toHaveFocus();
      if (change === "the focused control blurs before scrolling") {
        await act(async () => mark.blur());
        expect(document.activeElement).toBe(document.body);
      }

      const away = 68 * DISMISSED_STRIDE_PX;
      await scrollDismissed(window, away);
      expect(rowIds()).not.toContain(dismissedId(25));
      expect(document.activeElement).toBe(document.body);
      if (change === "another control takes focus and blurs") {
        await user.keyboard("f");
        const search = screen.getByRole("searchbox", { name: "Search asks" });
        expect(search).toHaveFocus();
        act(() => search.blur());
      } else if (change === "the origin leaves the loaded rows and returns") {
        const queryKey = dismissedThreadsQuery().queryKey;
        const list = view.box();
        held = loaded.filter((thread) => thread.thread_id !== "d25");
        await act(() => view.client.refetchQueries({ queryKey }));
        await waitFor(() =>
          expect(list.querySelector("[data-inbox-row]")).toHaveAttribute("aria-setsize", "79")
        );
        held = loaded;
        await act(() => view.client.refetchQueries({ queryKey }));
        await waitFor(() =>
          expect(list.querySelector("[data-inbox-row]")).toHaveAttribute("aria-setsize", "80")
        );
        expect(rowIds()).not.toContain(dismissedId(25));
      }
      expect(document.activeElement).toBe(document.body);

      await user.keyboard("j");
      await scrollDismissed(window, window.scrollY);
      expect(shortRow(dismissedId(1))).toHaveFocus();
    } finally {
      view.close();
    }
  });

  test("a row scrolled out of the window is drawn again when the person scrolls back", async () => {
    const view = openDismissed(() => [dismissedThreads(60)]);
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(5)));
      const first = rowIds();
      const box = view.box();
      await scrollDismissed(box, 40 * DISMISSED_STRIDE_PX);
      expect(rowIds()).not.toContain(dismissedId(5));
      await scrollDismissed(box, 0);
      expect(rowIds()).toEqual(first);
    } finally {
      view.close();
    }
  });

  test("a row another tab restores stays drawn in its place while it stays the row under the hand, the focus inside it and nothing scrolled, and once it is not the view draws it no more", async () => {
    let held = dismissedThreads(30);
    const view = openDismissed(() => [held]);
    const user = userEvent.setup();
    try {
      const id = dismissedId(3);
      await waitFor(() => expect(rowIds()).toContain(id));
      const before = rowIds();
      const mark = markOf(id);
      act(() => mark.focus());

      held = held.filter((thread) => thread.thread_id !== "d3");
      await act(() => view.client.refetchQueries({ queryKey: dismissedThreadsQuery().queryKey }));
      await afterFrameAndTasks();
      expect(rowIds()).toEqual(before);
      expect(document.activeElement).toBe(mark);
      expect(view.box().scrollTop).toBe(0);

      const next = markOf(dismissedId(4));
      for (let pressed = 0; pressed < 20 && document.activeElement !== next; pressed += 1) {
        await user.tab();
        if (document.activeElement !== next) expect(rowIds()).toContain(id);
      }
      expect(document.activeElement).toBe(next);
      await waitFor(() => expect(rowIds()).not.toContain(id));
      expect(rowIds()).toEqual(
        held.slice(0, rowIds().length).map((row) => `reply:${row.thread_id}`)
      );
    } finally {
      view.close();
    }
  });

  test.each([
    {
      cancelled: false,
      change: "a second j takes the focus on to the row it selects",
      key: "j",
    },
    {
      cancelled: false,
      change: "k back keeps the focus on the row it returns to",
      key: "k",
    },
    {
      cancelled: true,
      change: "a row the reader focused between keeps the focus",
      key: "j",
    },
  ] as const)(
    "beside the list, a step taken before the window draws the row the step before it selected: $change",
    async ({ cancelled, key }) => {
      const view = openDismissed(() => [dismissedThreads(80)]);
      const user = userEvent.setup();
      try {
        await waitFor(() => expect(rowIds()).toContain(dismissedId(1)));
        await endWindowScroll();
        const drawn = rowIds();
        const origin = drawn.at(-1) ?? "";
        const n = Number(origin.slice("reply:d".length));
        const first = dismissedId(n + 1);
        const second = dismissedId(n + 2);
        const other = drawn.at(-2) ?? "";
        await user.click(shortRow(origin));
        expect(shortRow(origin)).toHaveFocus();
        expect(rowIds()).not.toContain(first);
        expect(rowIds()).not.toContain(second);
        await user.keyboard("j");
        expect(address()).toContain(encodeURIComponent(first));
        expect(rowIds()).not.toContain(first);
        expect(rowIds()).not.toContain(second);
        if (cancelled) act(() => shortRow(other).focus({ preventScroll: true }));
        await user.keyboard(key);
        const selected = key === "k" ? origin : second;
        const focused = cancelled ? other : selected;
        expect(address()).toContain(encodeURIComponent(selected));
        if (key === "k") expect(shortRow(origin)).toHaveFocus();
        if (cancelled) expect(shortRow(other)).toHaveFocus();
        const box = view.box();
        await scrollDismissed(box, box.scrollTop);
        await afterFrameAndTasks();
        expect(selectedIds()).toEqual([selected]);
        expect(shortRow(focused)).toHaveFocus();
        const rect = shortRow(focused).getBoundingClientRect();
        expect(rect.top).toBeGreaterThanOrEqual(0);
        expect(rect.bottom).toBeLessThanOrEqual(DISMISSED_BOX_PX);
      } finally {
        view.close();
      }
    }
  );

  test.each([
    {
      blurred: false,
      change: "j,k keeps focus on the original row immediately and after draw",
      key: "k",
    },
    { blurred: true, change: "j, blur origin, j starts at the first row", key: "j" },
  ] as const)(
    "in list mode, a step taken before the window draws: $change",
    async ({ blurred, key }) => {
      const view = openDismissed(() => [dismissedThreads(80)], "narrow page");
      const user = userEvent.setup();
      try {
        await waitFor(() => expect(rowIds()).toContain(dismissedId(1)));
        await endWindowScroll();
        if (blurred) {
          // The first row must need a draw, not only focus on a row left in the old window.
          await scrollDismissed(window, 22 * DISMISSED_STRIDE_PX);
          expect(rowIds()).not.toContain(dismissedId(1));
        }
        const origin = rowIds().at(-1) ?? "";
        const n = Number(origin.slice("reply:d".length));
        const first = dismissedId(n + 1);
        const second = dismissedId(n + 2);
        act(() => shortRow(origin).focus({ preventScroll: true }));
        await user.keyboard("j");
        expect(rowIds()).not.toContain(first);
        expect(rowIds()).not.toContain(second);
        if (blurred) {
          // Only ownership can refuse the stale target before a render reads the blur.
          const before = window.scrollY;
          act(() => {
            shortRow(origin).blur();
            fireEvent.keyDown(document.body, { key: "j" });
          });
          expect(window.scrollY).toBeLessThan(before);
          expect(document.body).toHaveFocus();
          expect(rowIds()).not.toContain(dismissedId(1));
        } else {
          await user.keyboard(key);
        }
        const target = blurred ? dismissedId(1) : key === "k" ? origin : second;
        if (key === "k") expect(shortRow(target)).toHaveFocus();
        await scrollDismissed(window, window.scrollY);
        await afterFrameAndTasks();
        expect(selectedIds()).toEqual([]);
        expect(shortRow(target)).toHaveFocus();
        const rect = shortRow(target).getBoundingClientRect();
        expect(rect.top).toBeGreaterThanOrEqual(0);
        expect(rect.bottom).toBeLessThanOrEqual(DISMISSED_BOX_PX);
      } finally {
        view.close();
      }
    }
  );

  test.each([
    "focus moves to search",
    "the target leaves",
    "the origin leaves the window",
  ] as const)("an undrawn drawer step when %s", async (change) => {
    const loaded = dismissedThreads(60);
    let held = loaded;
    const view = openDismissed(() => [held], "drawer");
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(1)));
      await endWindowScroll();
      const drawn = rowIds();
      const originId = drawn.at(-1) ?? "";
      const target = dismissedId(drawn.length + 1);
      const origin = shortRow(originId);
      const box = view.box();
      const queryKey = dismissedThreadsQuery().queryKey;
      expect(rowIds()).not.toContain(target);
      act(() => origin.focus());
      await user.keyboard("j");
      const assigned = box.scrollTop;
      // happy-dom does not deliver the scroll event until this test sends it.
      expect(assigned).toBeGreaterThan(0);
      expect(rowIds()).not.toContain(target);
      expect(origin).toHaveFocus();

      const search = screen.getByRole("searchbox", { name: "Search asks" });
      if (change === "focus moves to search") {
        act(() => search.focus());
        expect(search).toHaveFocus();
      } else if (change === "the target leaves") {
        held = loaded.filter((item) => `reply:${item.thread_id}` !== target);
        await act(() => view.client.refetchQueries({ queryKey }));
        await waitFor(() => expect(origin).toHaveAttribute("aria-setsize", "59"));
        held = loaded;
        await act(() => view.client.refetchQueries({ queryKey }));
        await waitFor(() => expect(origin).toHaveAttribute("aria-setsize", "60"));
      } else {
        // A live read moves the focused row down, outside the window but still loaded.
        const moved = loaded[drawn.length - 1];
        if (moved === undefined) throw new Error("the origin must be in the loaded rows");
        held = [
          ...loaded.filter((item) => item !== moved),
          { ...moved, dismissed_at: "2000-01-01T00:00:00Z" },
        ];
        await act(() => view.client.refetchQueries({ queryKey }));
        await waitFor(() => expect(rowIds()).not.toContain(originId));
      }

      await scrollDismissed(box, assigned);
      if (change === "the origin leaves the window") {
        expect(shortRow(target)).toHaveAttribute("aria-setsize", "60");
        expect(shortRow(target)).toHaveFocus();
      } else {
        expect(rowIds()).toContain(target);
        expect(shortRow(target)).not.toHaveFocus();
        expect(change === "focus moves to search" ? search : origin).toHaveFocus();
      }
    } finally {
      view.close();
    }
  });

  test("a scroll that brings the window to the end of the loaded rows reads the next page once, with the first page's cursor", async () => {
    const view = openDismissed(() => [dismissedThreads(40), dismissedThreads(40, 41)]);
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(1)));
      await endWindowScroll();
      expect(view.cursors()).toEqual([]);
      const box = view.box();
      const loadedEnd = 40 * DISMISSED_STRIDE_PX - DISMISSED_GAP_PX;
      await scrollDismissed(box, loadedEnd - DISMISSED_BOX_PX);
      await afterFrameAndTasks();
      expect(view.cursors()).toEqual(["page-1"]);
      await scrollDismissed(box, loadedEnd);
      await waitFor(() => expect(rowIds()).toContain(dismissedId(50)));
      expect(view.cursors()).toEqual(["page-1"]);
    } finally {
      view.close();
    }
  });

  // The selection bar's hand-off reads every row the Dismissed view holds, the rows its window has
  // not drawn included, as its selection covers them (`MarkedList`'s `order`), and the window draws
  // the row marked last where it has not (`drawRow`). So the focus lands on that row's mark, out of
  // sight or not, where a hand-off that read only the drawn rows would land on another row's mark.
  test("Clear selection, with the row marked last scrolled out of the window, has the window draw that row and lands the focus on its mark", async () => {
    const view = openDismissed(() => [dismissedThreads(60)]);
    const user = userEvent.setup();
    try {
      const marked = dismissedId(5);
      await waitFor(() => expect(rowIds()).toContain(marked));
      await user.click(markOf(marked));
      await screen.findByText("1 selected");
      const box = view.box();
      const away = 40 * DISMISSED_STRIDE_PX;
      await scrollDismissed(box, away);
      expect(rowIds()).not.toContain(marked);

      await user.click(screen.getByRole("button", { name: "Clear selection" }));
      // The landing waits for the foot's own pass, then asks the window to draw the row.
      await waitFor(() => expect(box.scrollTop).toBeLessThan(away));
      // happy-dom does not deliver the scroll event for the window's scroll request.
      await scrollDismissed(box, box.scrollTop);
      await waitFor(() => expect(markOf(marked)).toHaveFocus());
      const mark = markOf(marked).getBoundingClientRect();
      expect(mark.top).toBeGreaterThanOrEqual(0);
      expect(mark.bottom).toBeLessThanOrEqual(DISMISSED_BOX_PX);
    } finally {
      view.close();
    }
  });

  // A Move to Inbox names its row until the list no longer holds it, drawn or not. Pointer motion
  // holds the old read after Dispatch takes the row. The selection may already name the next row,
  // but neither it nor the bar may draw or scroll to that destination before the acted row goes.
  // Once the pointer rests, the bar draws the named destination and focuses the row, not its mark.
  // An unticked last mark does not replace the action's destination.
  test("Move to Inbox with an unticked last mark waits for its undrawn row to leave the motion-held list before drawing and focusing the row after it", async () => {
    let held = dismissedThreads(60);
    const view = openDismissed(() => [held]);
    const answer = Promise.withResolvers<{ dismissed: number }>();
    const moved = answerInboxDismisses().mockImplementation(async (body) => {
      const taken = await answer.promise;
      const named = new Set(body.threads);
      held = held.filter((thread) => !named.has(`reply:${thread.thread_id}`));
      return taken;
    });
    const user = userEvent.setup();
    try {
      const marked = dismissedId(5);
      const destination = dismissedId(6);
      const lastUnticked = dismissedId(3);
      await waitFor(() => expect(rowIds()).toContain(marked));
      await user.click(markOf(marked));
      await user.click(markOf(lastUnticked));
      await screen.findByText("2 selected");
      await user.click(markOf(lastUnticked));
      await screen.findByText("1 selected");
      const box = view.box();
      const away = 40 * DISMISSED_STRIDE_PX;
      await scrollDismissed(box, away);
      expect(rowIds()).not.toContain(marked);
      expect(rowIds()).not.toContain(destination);
      const loaded = () => document.querySelector("[data-inbox-row]")?.getAttribute("aria-setsize");
      expect(loaded()).toBe("60");

      travel();
      // A move every 50 ms, well inside the motion hold's settle time however long a render
      // between two of them takes: the earlier timer runs first once that render ends.
      const travelling = setInterval(travel, 50);
      try {
        const move = screen.getByRole("button", { name: "Move to Inbox selected threads" });
        act(() => move.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(moved).toHaveBeenCalledTimes(1));
        expect(moved.mock.calls[0]?.[0]).toEqual({ restore: true, threads: [marked] });
        const stop = screen.getByTestId("inbox-list");
        await waitFor(() => expect(stop).toHaveFocus());
        await act(async () => {
          answer.resolve({ dismissed: 1 });
          await answer.promise;
        });
        await afterFrameAndTasks();
        await afterFrameAndTasks();
        // Dispatch took the move, and the read the hold keeps still holds the row.
        expect(loaded()).toBe("60");
        expect(stop).toHaveFocus();
        expect(box.scrollTop).toBe(away);
        expect(rowIds()).not.toContain(destination);
      } finally {
        clearInterval(travelling);
      }

      rest();
      await waitFor(() => expect(loaded()).toBe("59"));
      await waitFor(() => expect(box.scrollTop).toBeLessThan(away));
      // happy-dom does not deliver the scroll event for the bar's drawing request.
      await scrollDismissed(box, box.scrollTop);
      const landing = shortRow(destination);
      await waitFor(() => expect(landing).toHaveFocus());
      expect(selectedIds()).toEqual([destination]);
      expect(markOf(destination)).not.toHaveFocus();
      expect(rowIds()).not.toContain(marked);
      const shown = landing.getBoundingClientRect();
      expect(shown.top).toBeGreaterThanOrEqual(0);
      expect(shown.bottom).toBeLessThanOrEqual(DISMISSED_BOX_PX);
    } finally {
      view.close();
    }
  });

  // Beside the list, the reader's Move to Inbox of the Dismissed view's last row from the reading
  // column's head takes the row and the column away and leaves no row and no column stop. The loss
  // is the reader's, so the focus goes to the list's own stop (`focusEmptyList`), never to the
  // body.
  test("Move to Inbox of the last row from the reading column's head puts the focus on the list's own stop", async () => {
    const view = openDismissed(() => [dismissedThreads(1)]);
    const answer = Promise.withResolvers<{ dismissed: number }>();
    answerInboxDismisses().mockReturnValue(answer.promise);
    const user = userEvent.setup();
    try {
      const only = dismissedId(1);
      await waitFor(() => expect(rowIds()).toEqual([only]));
      await user.click(shortRow(only));
      await waitFor(() => expect(selectedIds()).toEqual([only]));
      const pane = within(await screen.findByTestId("inbox-pane"));
      await user.click(pane.getByRole("button", { name: /^Move to Inbox: / }));
      await waitFor(() => expect(rowIds()).toEqual([]));
      await afterFrameAndTasks();
      expect(screen.queryByTestId("inbox-pane")).toBeNull();
      expect(document.activeElement).toBe(screen.getByTestId("inbox-list"));
    } finally {
      await act(async () => {
        answer.resolve({ dismissed: 1 });
      });
      view.close();
    }
  });
});
